package group

import (
	"context"
	"hash/fnv"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"

	"golang.org/x/net/publicsuffix"
)

// ut_balance spreads connections over its members: each site (registrable
// domain, or the address when there is no domain) goes to one member, chosen
// by rendezvous hashing among the members that pass their quality test.
// Taking a member out moves only the sites it had. Members are meant to be
// different protocols of the same server, so the exit address stays the same
// whichever carries a site.
//
// Checks reuse URLTestGroup with ut_quality (timed, idle and network-change
// behaviour as urltest). Connections are not interrupted when the best
// member changes: a site keeps its member until that member degrades.

const balanceRecheckIntervalUT = 30 * time.Second

func RegisterBalanceUT(registry *outbound.Registry) {
	outbound.Register[option.UTBalanceOutboundOptions](registry, C.TypeUTBalance, NewBalanceUT)
}

var (
	_ adapter.OutboundGroup           = (*BalanceUT)(nil)
	_ adapter.URLTestGroup            = (*BalanceUT)(nil)
	_ adapter.InterfaceUpdateListener = (*BalanceUT)(nil)
)

type BalanceUT struct {
	outbound.Adapter
	ctx         context.Context
	outbound    adapter.OutboundManager
	logger      log.ContextLogger
	tags        []string
	link        string
	interval    time.Duration
	idleTimeout time.Duration
	quality     *urlTestQualityUT
	group       *URLTestGroup
	checkAccess sync.Mutex
	lastRecheck atomic.Int64
}

func NewBalanceUT(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.UTBalanceOutboundOptions) (adapter.Outbound, error) {
	quality, err := newURLTestQualityUT(options.UTQuality)
	if err != nil {
		return nil, err
	}
	if quality == nil {
		quality, _ = newURLTestQualityUT(&option.UTQualityOptions{})
	}
	balance := &BalanceUT{
		Adapter:     outbound.NewAdapter(C.TypeUTBalance, tag, []string{N.NetworkTCP, N.NetworkUDP}, options.Outbounds),
		ctx:         ctx,
		outbound:    service.FromContext[adapter.OutboundManager](ctx),
		logger:      logger,
		tags:        options.Outbounds,
		link:        options.URL,
		interval:    time.Duration(options.Interval),
		idleTimeout: time.Duration(options.IdleTimeout),
		quality:     quality,
	}
	if len(balance.tags) == 0 {
		return nil, E.New("missing tags")
	}
	tagSet := make(map[string]struct{}, len(balance.tags))
	for _, tag := range balance.tags {
		if _, loaded := tagSet[tag]; loaded {
			return nil, E.New("duplicate tag: ", tag)
		}
		tagSet[tag] = struct{}{}
	}
	return balance, nil
}

func (b *BalanceUT) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	switch stage {
	case adapter.StartStateStart:
		outbounds := make([]adapter.Outbound, 0, len(b.tags))
		for i, tag := range b.tags {
			detour, loaded := b.outbound.Outbound(tag)
			if !loaded {
				return E.New("outbound ", i, " not found: ", tag)
			}
			outbounds = append(outbounds, detour)
		}
		group, err := NewURLTestGroup(b.ctx, b.outbound, b.logger, outbounds, b.link, b.interval, 0, b.idleTimeout, false)
		if err != nil {
			return err
		}
		group.ut = b.quality
		b.group = group
	case adapter.StartStateStarted:
		b.group.PostStart()
		scope.Add(b.group.Close)
	}
	return nil
}

func (b *BalanceUT) All() []string {
	return b.tags
}

// Selected is the member with the best score: what the dashboard shows as
// current, and what a parent group's RealTag resolves to.
func (b *BalanceUT) Selected(network string) adapter.Outbound {
	var selected adapter.Outbound
	if network == N.NetworkUDP {
		selected = b.group.selectedOutboundUDP.Load()
	} else {
		selected = b.group.selectedOutboundTCP.Load()
	}
	if selected == nil {
		selected, _ = b.group.Select(network)
	}
	return selected
}

// AttachConnection keeps the checks running; connections are not tracked,
// since none is interrupted.
func (b *BalanceUT) AttachConnection(closer io.Closer) func() {
	b.group.Touch()
	return func() {}
}

func (b *BalanceUT) URLTest(ctx context.Context) (map[string]uint16, error) {
	return b.group.URLTest(ctx)
}

func (b *BalanceUT) PerformUpdateCheck() {
	if b.group.performUpdateCheck() {
		b.group.history.NotifyUpdated()
	}
}

func (b *BalanceUT) InterfaceUpdated(ctx context.Context) {
	group := b.group
	if group == nil {
		return
	}
	if group.pause.IsDevicePaused() || group.pause.IsNetworkPaused() {
		return
	}
	go func() {
		b.checkAccess.Lock()
		defer b.checkAccess.Unlock()
		if ctx.Err() != nil {
			return
		}
		group.CheckOutbounds(ctx, true)
	}()
}

func (b *BalanceUT) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	b.group.Touch()
	detour := b.pick(ctx, N.NetworkName(network), destination)
	if detour == nil {
		return nil, E.New("missing supported outbound")
	}
	conn, err := detour.DialContext(ctx, network, destination)
	if err != nil {
		b.failed(ctx, detour, err)
		return nil, err
	}
	return conn, nil
}

func (b *BalanceUT) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	b.group.Touch()
	detour := b.pick(ctx, N.NetworkUDP, destination)
	if detour == nil {
		return nil, E.New("missing supported outbound")
	}
	conn, err := detour.ListenPacket(ctx, destination)
	if err != nil {
		b.failed(ctx, detour, err)
		return nil, err
	}
	return conn, nil
}

// failed retests the members after a failed dial, at most every
// balanceRecheckIntervalUT: a member that went down is then left out.
func (b *BalanceUT) failed(ctx context.Context, detour adapter.Outbound, err error) {
	b.logger.ErrorContext(ctx, err)
	if E.IsClosedOrCanceled(err) {
		return
	}
	now := time.Now().UnixNano()
	last := b.lastRecheck.Load()
	if now-last < int64(balanceRecheckIntervalUT) || !b.lastRecheck.CompareAndSwap(last, now) {
		return
	}
	b.logger.Debug("outbound ", detour.Tag(), " failed, retesting the members of ", b.Tag())
	go b.group.CheckOutbounds(b.ctx, true)
}

// pick chooses the member for a connection: among the usable members (those
// that pass their quality test), the one with the highest hash of site and
// tag. With none usable, any member that supports the network.
func (b *BalanceUT) pick(ctx context.Context, network string, destination M.Socksaddr) adapter.Outbound {
	site := balanceSiteUT(ctx, destination)
	var (
		best     adapter.Outbound
		bestHash uint64
		fallback adapter.Outbound
	)
	for _, detour := range b.group.outbounds {
		if !common.Contains(detour.Network(), network) {
			continue
		}
		if fallback == nil {
			fallback = detour
		}
		if _, usable := b.group.scoreUT(RealTag(detour, network)); !usable {
			continue
		}
		hash := balanceHashUT(site, detour.Tag())
		if best == nil || hash > bestHash {
			best = detour
			bestHash = hash
		}
	}
	if best == nil {
		if selected, _ := b.group.Select(network); selected != nil {
			return selected
		}
		return fallback
	}
	return best
}

// balanceSiteUT is the key a connection is placed by: the registrable domain
// (eTLD+1) of the sniffed or requested domain, else the destination address.
func balanceSiteUT(ctx context.Context, destination M.Socksaddr) string {
	domain := ""
	if metadata := adapter.ContextFrom(ctx); metadata != nil {
		domain = metadata.Domain
		if domain == "" && metadata.Destination.IsFqdn() {
			domain = metadata.Destination.Fqdn
		}
	}
	if domain == "" && destination.IsFqdn() {
		domain = destination.Fqdn
	}
	if domain == "" {
		return destination.Addr.String()
	}
	if site, err := publicsuffix.EffectiveTLDPlusOne(domain); err == nil {
		return site
	}
	return domain
}

func balanceHashUT(site, tag string) uint64 {
	hash := fnv.New64a()
	hash.Write([]byte(site))
	hash.Write([]byte{0})
	hash.Write([]byte(tag))
	return hash.Sum64()
}
