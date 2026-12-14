package group

import (
	"context"
	"fmt"
	"net/netip"
	"testing"

	"github.com/sagernet/sing-box/adapter"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func TestBalanceSiteUT(t *testing.T) {
	sniffed := adapter.WithContext(context.Background(), &adapter.InboundContext{Domain: "video.cdn.example.co.uk"})
	if site := balanceSiteUT(sniffed, M.ParseSocksaddr("192.0.2.1:443")); site != "example.co.uk" {
		t.Fatalf("sniffed domain: %q", site)
	}
	requested := adapter.WithContext(context.Background(), &adapter.InboundContext{Destination: M.ParseSocksaddrHostPort("www.example.com", 443)})
	if site := balanceSiteUT(requested, M.Socksaddr{}); site != "example.com" {
		t.Fatalf("requested domain: %q", site)
	}
	if site := balanceSiteUT(context.Background(), M.ParseSocksaddrHostPort("api.example.org", 443)); site != "example.org" {
		t.Fatalf("destination domain: %q", site)
	}
	address := M.SocksaddrFrom(netip.MustParseAddr("192.0.2.7"), 443)
	if site := balanceSiteUT(context.Background(), address); site != "192.0.2.7" {
		t.Fatalf("address: %q", site)
	}
}

func newBalanceUT(members ...adapter.Outbound) *BalanceUT {
	return &BalanceUT{group: newQualityGroupUT(members...)}
}

func balanceContextUT(domain string) context.Context {
	return adapter.WithContext(context.Background(), &adapter.InboundContext{Domain: domain})
}

func TestBalancePickUT(t *testing.T) {
	members := []adapter.Outbound{
		&flakyOutboundUT{tag: "balance-a"},
		&flakyOutboundUT{tag: "balance-b"},
		&flakyOutboundUT{tag: "balance-c"},
	}
	for _, member := range members {
		storeQualityRecordUT(member.Tag(), qualityWithLossUT(100, 0))
		storeQualityRecordUT(member.Tag(), qualityWithLossUT(100, 0))
	}
	balance := newBalanceUT(members...)

	before := make(map[string]string)
	used := make(map[string]bool)
	for i := range 200 {
		site := fmt.Sprintf("site%d.example", i)
		picked := balance.pick(balanceContextUT("www."+site), N.NetworkTCP, M.Socksaddr{})
		if again := balance.pick(balanceContextUT("cdn."+site), N.NetworkTCP, M.Socksaddr{}); again != picked {
			t.Fatalf("%s: www went to %s, cdn to %s", site, picked.Tag(), again.Tag())
		}
		before[site] = picked.Tag()
		used[picked.Tag()] = true
	}
	if len(used) != len(members) {
		t.Fatalf("200 sites used only %v", used)
	}

	// balance-b degrades: only its sites move.
	storeQualityRecordUT("balance-b", qualityWithLossUT(100, 5))
	storeQualityRecordUT("balance-b", qualityWithLossUT(100, 5))
	for site, tag := range before {
		picked := balance.pick(balanceContextUT(site), N.NetworkTCP, M.Socksaddr{}).Tag()
		if picked == "balance-b" {
			t.Fatalf("%s still goes to the degraded member", site)
		}
		if tag != "balance-b" && picked != tag {
			t.Fatalf("%s moved from %s to %s although its member is fine", site, tag, picked)
		}
	}
}

func TestBalancePickUTWithoutUsableMember(t *testing.T) {
	a := &flakyOutboundUT{tag: "balance-none-a"}
	b := &flakyOutboundUT{tag: "balance-none-b"}
	balance := newBalanceUT(a, b)
	if picked := balance.pick(balanceContextUT("example.com"), N.NetworkTCP, M.Socksaddr{}); picked != a {
		t.Fatalf("untested members: picked %v, want the first", picked)
	}
	storeQualityRecordUT("balance-none-a", qualityWithLossUT(100, 10))
	storeQualityRecordUT("balance-none-b", qualityWithLossUT(100, 10))
	if picked := balance.pick(balanceContextUT("example.com"), N.NetworkTCP, M.Socksaddr{}); picked == nil {
		t.Fatal("every member down: picked nothing instead of falling back")
	}
}
