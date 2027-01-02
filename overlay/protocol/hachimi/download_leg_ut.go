package hachimi

import (
	"context"
	"time"

	"github.com/sagernet/sing-box/common/tls"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	E "github.com/sagernet/sing/common/exceptions"
)

// Only re-build explicitly replaced components. In particular the default
// limiter is shared by both client legs, not two independent full budgets.
func configureDownloadLeg(ctx context.Context, logger log.ContextLogger, base option.HachimiOutboundOptions, target *hachimi.DownloadOptions) error {
	d := base.Download
	if d.HandshakePorts != nil && (*d.HandshakePorts < 1 || *d.HandshakePorts > 4) {
		return E.New("handshake_ports must be between 1 and 4")
	}
	if d.Obfs != nil {
		base.Obfs = d.Obfs
	}
	obfs, err := obfsOptions(base.Obfs)
	if err != nil {
		return err
	}
	if d.PathSelection != nil {
		base.PathSelection = d.PathSelection
	}
	if d.HandshakePorts != nil {
		base.HandshakePorts = *d.HandshakePorts
	}
	if d.MaxMbps != nil {
		base.MaxMbps = *d.MaxMbps
	}
	if d.QueueTarget != nil {
		base.QueueTarget = *d.QueueTarget
	}
	if d.ExperimentalCongestion != nil {
		base.ExperimentalCongestion = d.ExperimentalCongestion
	}
	cc, err := congestionOptions(base.MaxMbps, time.Duration(base.QueueTarget), base.ExperimentalCongestion)
	if err != nil {
		return err
	}
	var legTLS tls.Config
	if d.TLS != nil {
		if !d.TLS.Enabled {
			return E.New("tls.enabled required")
		}
		address := d.Server
		if address == "" {
			address = base.Server
		}
		resolver := base.DomainResolver
		if d.Dialer != nil {
			resolver = d.Dialer.DomainResolver
		}
		legTLS, err = tls.NewClientWithOptions(tls.ClientOptions{
			Context: ctx, Logger: logger, ServerAddress: address,
			Options: *d.TLS, DomainResolver: resolver,
		})
		if err != nil {
			return E.Cause(err, "tls")
		}
	}
	target.Configure = func(o *hachimi.ClientOptions) {
		if legTLS != nil {
			o.TLSConfig = legTLS
		}
		if d.MaxMbps == nil {
			settings := cc
			settings.Limiter = o.Congestion.Limiter
			o.Congestion = settings
		} else {
			o.Congestion = cc
		}
		o.MeowPassword, o.MeowFEC, o.MeowAdaptiveMTU = obfs.meowPassword, obfs.fec, obfs.adaptiveMTU
		o.PathSelection = pathSelectionOptions(base.PathSelection)
		o.HandshakePorts = handshakePorts(base)
	}
	return nil
}

// dependencies are the outbounds that either connection goes through: they
// start first, and a circle is refused.
func dependencies(options option.HachimiOutboundOptions) []string {
	var tags []string
	if tag := options.Detour.Tag; tag != "" {
		tags = append(tags, tag)
	}
	if d := options.Download; d != nil && d.Dialer != nil {
		if tag := d.Dialer.Detour.Tag; tag != "" && tag != options.Detour.Tag {
			tags = append(tags, tag)
		}
	}
	return tags
}
