package hachimi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func newTestEvidence(t *testing.T) *Evidence {
	t.Helper()
	e := NewEvidence(filepath.Join(t.TempDir(), "evidence.jsonl"), "1.0-test")
	if err := e.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		e.access.Lock()
		defer e.access.Unlock()
		e.file.Close()
		e.file = nil
	})
	return e
}

func newTestEvidenceReporter() *Reporter {
	r := NewEvidenceReporter("1.0-test")
	r.second = 100 * time.Millisecond
	return r
}

func startEvidenceService(t *testing.T, ctx context.Context, logs *testLogger, e *Evidence, takeLogs bool) M.Socksaddr {
	return startServiceWith(t, ctx, nil, "127.0.0.1:0", ServiceOptions{
		Logger: logs, Trace: true, MeowPassword: fecMode.meow, MeowFEC: true, Handler: echoHandler{},
		Congestion: congestion.Options{Limiter: congestion.NewRateLimiter(12_500_000)}, TakeLogs: takeLogs, Evidence: e,
	})
}

func (e *Evidence) read(t *testing.T) (lines []evidenceLine) {
	t.Helper()
	text, err := os.ReadFile(e.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		var l evidenceLine
		if err = json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		lines = append(lines, l)
	}
	return lines
}

// those returns the records of a kind from a source, once count are there.
func (e *Evidence) those(t *testing.T, source, kind string, count int) (found []evidenceLine) {
	t.Helper()
	for range 200 {
		found = nil
		for _, line := range e.read(t) {
			if line.Source == source && line.Record.Kind == kind {
				found = append(found, line)
			}
		}
		if len(found) >= count {
			return found
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%d of %d records: %s %s", len(found), count, source, kind)
	return nil
}

// The file of the server alone tells what both ends saw of a connection, and
// of a pair, also of one that is gone: under its own name, once, though the
// next one brought it.
func TestEvidence(t *testing.T) {
	for _, split := range []bool{false, true} {
		t.Run(fmt.Sprint("split ", split), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			serverLogs, file, reporter := newTestLogger(t), newTestEvidence(t), newTestEvidenceReporter()
			options := tracedOptions(t, ctx, fecMode, startEvidenceService(t, ctx, serverLogs, file, false), newTestLogger(t))
			options.Report, options.Evidence, options.Carrier = reporter, reporter, "udp"
			legs := []string{"both"}
			if split {
				legs = []string{"up", "down"}
				options.Download = &DownloadOptions{Dialer: N.SystemDialer, ServerAddress: startEvidenceService(t, ctx, serverLogs, file, false), Carrier: "udp"}
			}
			client := startClient(t, options)
			if err := smallEcho(ctx, client); err != nil {
				t.Fatal(err)
			}
			file.those(t, sourceClient, "seal", 1)

			client.connAccess.Lock()
			first := client.conn
			client.connAccess.Unlock()
			first.closeWithError(errors.New("cut off at secret.test"))
			if err := smallEcho(ctx, client); err != nil {
				t.Fatal(err)
			}
			file.those(t, sourceClient, "seal", 2)
			closed := file.those(t, sourceClient, "close", len(legs))
			if len(closed) != len(legs) {
				t.Errorf("%d connections closed, not %d", len(closed), len(legs))
			}

			links := file.those(t, sourceServer, "link", 2)
			if len(links) != 2 {
				t.Fatalf("%d links", len(links))
			}
			for _, line := range closed {
				reason := "other"
				if line.Record.Leg == "down" {
					reason = "closed" // because the other is
				}
				if line.Record.Conn != links[0].Record.S["there"] || line.Record.S["reason"] != reason {
					t.Errorf("not the first connection: %+v", line.Record)
				}
			}
			theirs := file.those(t, sourceClient, "stream", 2)
			ours := file.those(t, sourceServer, "stream", 2)
			if len(theirs) != 2 || len(ours) != 2 {
				t.Fatalf("%d and %d streams", len(theirs), len(ours))
			}
			for i, link := range links {
				if link.Client != reporter.run || link.Scope != "u1" {
					t.Errorf("link: %+v", link)
				}
				for _, stream := range []evidenceRecord{theirs[i].Record, ours[i].Record} {
					if stream.N["up_bytes"] != 20_000 || stream.N["down_bytes"] != 20_000 || stream.N["ref"] != theirs[i].Record.N["ref"] {
						t.Errorf("stream: %+v", stream)
					}
				}
				if theirs[i].Record.Conn != link.Record.S["there"] || ours[i].Record.Conn != link.Record.Conn {
					t.Errorf("the streams %q and %q are not of link %+v", theirs[i].Record.Conn, ours[i].Record.Conn, link.Record)
				}
			}
			for _, line := range file.those(t, sourceClient, "sum", 2*len(legs)) {
				n := line.Record.N
				if up, down := line.Record.Leg != "down", line.Record.Leg != "up"; up != (n["app_tx"] == 20_000) || down != (n["app_rx"] == 20_000) || n["streams"] != 1 || n["fec_rx_source"] == 0 {
					t.Errorf("%s: %v", line.Record.Leg, n)
				}
			}

			var last, number uint64
			for _, line := range file.read(t) {
				if line.Line != last+1 || line.Epoch != file.epoch {
					t.Errorf("line %d after %d", line.Line, last)
				}
				last = line.Line
				record := line.Record
				if line.Source == sourceClient && record.Kind != "batch" {
					if record.Seq != number+1 {
						t.Errorf("record %d after %d", record.Seq, number)
					}
					number = record.Seq
				}
				if line.Source == sourceClient && !record.check() {
					t.Errorf("not allowed: %+v", record)
				}
			}
			heads := file.those(t, sourceClient, "batch", 2)
			if head := heads[len(heads)-1].Record.N; uint64(head["last"]) != number || head["dropped"] != 0 || head["retries"] != 0 {
				t.Errorf("the last batch: %v, the last record: %d", head, number)
			}
			text, _ := os.ReadFile(file.path)
			for _, secret := range []string{"echo.test", "127.0.0.1", "secret", testPassword, fecMode.meow} {
				if strings.Contains(string(text), secret) {
					t.Errorf("the file has %q", secret)
				}
			}
			if serverLogs.matching("client: ") != nil {
				t.Error("the log has lines of the client")
			}
		})
	}
}

// Who did not offer to take records gets none, and nobody gets what he did not
// ask for.
func TestEvidenceOffer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, test := range []struct {
		name               string
		evidence, takeLogs bool // of the server
		records            bool // of the client
		taken              bool
	}{
		{"records for a log", false, true, true, false},
		{"records for nothing", false, false, true, false},
		{"a log for records", true, false, false, false},
		{"both, a log", true, true, false, true},
		{"both, records", true, true, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var file *Evidence
			if test.evidence {
				file = newTestEvidence(t)
			}
			logs, reporter := newTestLogger(t), newTestReporter()
			if test.records {
				reporter = newTestEvidenceReporter()
			}
			options := tracedOptions(t, ctx, fecMode, startEvidenceService(t, ctx, logs, file, test.takeLogs), newTestLogger(t))
			options.Report = reporter
			client := startClient(t, options)
			reporter.Add(time.Now(), "a line")
			if err := smallEcho(ctx, client); err != nil {
				t.Fatal(err)
			}
			if test.taken {
				reporter.awaitSent(t)
			} else {
				time.Sleep(15 * reporter.second)
				if !reporter.pending() {
					t.Error("sent")
				}
			}
			if got := logs.matching("client: .* #") != nil; got != (test.taken && !test.records) {
				t.Error("lines in the log: ", got)
			}
			if file == nil {
				return
			}
			got := false
			for _, line := range file.read(t) {
				got = got || line.Source == sourceClient
			}
			if got != (test.taken && test.records) {
				t.Error("records in the file: ", got)
			}
		})
	}
}

// A client may send anything. What is not a record is counted, not kept; one
// that comes twice is kept twice, for the reader to tell.
func TestEvidenceTake(t *testing.T) {
	file := newTestEvidence(t)
	client := &evidenceOf{file, file.scope("one"), newEvidenceEpoch(), "1a2b3c4d"}
	good := `{"seq":1,"t_us":5,"kind":"open","c":"1a2b3c4d","leg":"up","n":{"quic_us":7}}`
	bad := []string{
		"secret", `{"seq":2}`, good + good, strings.Replace(good, `"up"`, `"secret"`, 1), strings.Replace(good, "1a2b3c4d", "secret.test", 1),
		strings.Replace(good, "quic_us", "secret", 1), strings.Replace(good, `"kind"`, `"secret":1,"kind"`, 1), strings.Replace(good, "open", "link", 1),
		strings.Replace(good, `"n"`, `"s":{"reason":"secret"},"n"`, 1), strings.Replace(good, `"n"`, `"s":{"source":"server_local"},"n"`, 1),
		strings.Replace(good, `"seq":1,`, "", 1), strings.Repeat("x", 2000),
		strings.Replace(good, "7}", "7"+strings.Repeat(" ", evidenceMaxLine)+"}", 1),
	}
	if err := client.take(strings.Join(append(bad, good, good, `{"t_us":6,"kind":"batch","n":{"last":1}}`), "\n")+"\n", time.Second); err != nil {
		t.Fatal(err)
	}
	received := file.those(t, sourceServer, "received", 1)[0].Record.N
	if received["records"] != 2 || received["bad"] != int64(len(bad)) || len(file.those(t, sourceClient, "open", 2)) != 2 {
		t.Errorf("received: %v", received)
	}
	if text, _ := os.ReadFile(file.path); strings.Contains(string(text), "secret") || strings.Contains(string(text), "xxx") {
		t.Error("kept what is no record")
	}
	if one, other := file.scope("one"), file.scope("other"); one != client.scope || other == one {
		t.Errorf("scopes %q and %q", one, other)
	}
}

func TestEvidenceFile(t *testing.T) {
	file := newTestEvidence(t)
	record := evidenceRecord{Kind: "pair"}
	file.evidence(record)
	if err := os.Remove(file.path); err != nil {
		t.Skip("in use: ", err) // Windows
	}
	file.checked = time.Time{}
	file.evidence(record)
	if lines := file.read(t); len(lines) != 1 || lines[0].Line != 3 {
		t.Errorf("after the file was removed: %+v", lines)
	}
	file.size = evidenceMaxFile
	file.evidence(record)
	if lines := file.read(t); len(lines) != 1 || lines[0].Line != 4 {
		t.Errorf("after the file was full: %+v", lines)
	}
	if info, err := os.Stat(file.path + ".1"); err != nil || info.Size() == 0 || info.Mode().Perm() != 0o600 {
		t.Errorf("the full file: %v, %v", info, err)
	}
	missing := NewEvidence(filepath.Join(t.TempDir(), "none", "evidence.jsonl"), "")
	if missing.Open() == nil {
		t.Error("opened a file in a directory that is not there")
	}
	missing.evidence(record) // does not do harm
}

// An old server answers every offer with "1" if it takes a log.
func TestEvidenceAnswer(t *testing.T) {
	records, lines := newTestEvidenceReporter(), newTestReporter()
	for _, test := range []struct {
		answer         string
		records, lines bool
	}{{"", false, false}, {"1", false, true}, {evidenceOffer, true, true}} {
		if records.takes(test.answer) != test.records || lines.takes(test.answer) != test.lines {
			t.Errorf("%q: %v %v", test.answer, records.takes(test.answer), lines.takes(test.answer))
		}
	}
	client, _, there, ok := parseOffer(records.offer(time.Now(), &attempt{label: "c=1a2b3c4d role=up"}))
	if !ok || client != "evidence/"+records.run || labelOf(there) != (connLabel{"1a2b3c4d", "up"}) {
		t.Errorf("an old server reads %q, %q, %v", client, there, ok)
	}
}

// The queue is bounded, and says what it has lost.
func TestEvidenceQueue(t *testing.T) {
	r := newTestEvidenceReporter()
	for range 20_000 {
		r.evidence(evidenceRecord{Kind: "fail", Conn: "1a2b3c4d", Leg: "up", S: map[string]string{"stage": "quic", "reason": "idle_timeout"}})
	}
	body, _ := r.batch()
	var head, first evidenceRecord
	lines := strings.Split(body, "\n")
	if json.Unmarshal([]byte(lines[0]), &head) != nil || json.Unmarshal([]byte(lines[1]), &first) != nil {
		t.Fatal(body[:400])
	}
	if r.size > reportBuffer || head.N["last"] != 20_001 || head.N["dropped"] == 0 || first.Seq != uint64(head.N["dropped"])+1 {
		t.Errorf("%d bytes, %v, then %d", r.size, head.N, first.Seq)
	}
}

func TestEvidenceRecords(t *testing.T) {
	for kind, names := range evidenceKinds {
		record := evidenceRecord{Seq: 1 << 40, At: 1 << 50, Kind: kind, Conn: "1a2b3c4d", Leg: "both", N: map[string]int64{}}
		for _, name := range names {
			record.N[name] = 1 << 45 // 35 TB, or a year
		}
		if text, _ := json.Marshal(record); len(text) > evidenceMaxLine {
			t.Errorf("%s: %d bytes", kind, len(text))
		}
	}
	for _, test := range []struct {
		err  error
		want string
	}{
		{E.Cause(&quic.IdleTimeoutError{}, "secret.test"), "idle_timeout"},
		{&net.OpError{Op: "dial", Err: errors.New("192.0.2.1 secret")}, "network"},
		{&quic.ApplicationError{Remote: true, ErrorMessage: "secret"}, "peer_closed"},
		{fmt.Errorf("secret: %w", io.EOF), "closed"},
		{errNoSplit, "no_split"},
		{E.Cause(silentError{errors.New("nothing for 30s")}, "secret"), "silent"},
		{errors.New("secret"), "other"},
	} {
		if got := evidenceReason(test.err); got != test.want {
			t.Errorf("%v: %s, not %s", test.err, got, test.want)
		}
	}
	bucket := new(streamBucket)
	good := 0
	for range 100 {
		if bucket.streamRecord(false) {
			good++
		}
	}
	if !bucket.streamRecord(true) || good < evidenceStreams-evidenceReserve-1 || good > evidenceStreams {
		t.Errorf("%d streams, then none that failed", good)
	}
	totals := map[string]bool{}
	for _, name := range evidenceTotals {
		totals[name] = true
	}
	if len(totals) != len(evidenceTotals) {
		t.Error("a name twice")
	}
}
