package client

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/retention"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
)

func runKitchen(ctx context.Context, o Options) (err error) {
	u, err := url.Parse(o.Server)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("--server requires an http or https URL without credentials")
	}
	if o.Dir == "" || o.Slots != 0 {
		return fmt.Errorf("kitchen mode requires a client directory and no worker slots")
	}
	if o.KitchenCapacity == 0 {
		o.KitchenCapacity = 1
	}
	if o.KitchenCapacity < 1 {
		return fmt.Errorf("kitchen capacity must be positive")
	}
	base := strings.TrimRight(u.String(), "/")
	dir, err := filepath.Abs(o.Dir)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(base))
	dir = filepath.Join(dir, "kitchen-transport", fmt.Sprintf("%x", sum))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "client.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("kitchen transport directory is already in use: %w", err)
	}
	journal, err := transport.OpenJournal(dir)
	if err != nil {
		return err
	}
	defer journal.Close()
	var execution *kitchenExecution
	if o.KitchenHome != "" {
		execution, err = openKitchenExecution(o, dir, journal)
		if err != nil {
			return err
		}
		o.KitchenCapabilities = execution.capabilities
		o.KitchenReconcile = execution.reconcile
		o.KitchenConnected = func(g control.Gateway) { execution.gateway = g }
		o.KitchenReceived = func(*transport.Journal) { execution.received(ctx) }
	}

	c := &Client{opts: o, base: base, http: o.HTTP, log: o.Logger}
	if c.http == nil {
		c.http = &http.Client{}
	}
	if c.log == nil {
		c.log = slog.Default()
	}
	interval := o.RetryEvery
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			err = nil
		}
		cancel()
		if execution != nil {
			execution.tasks.Wait()
		}
	}()
	go func() {
		select {
		case <-ctx.Done():
		case <-o.Interrupts:
			cancel()
		}
	}()
	c.log.Info("kitchen transport starting", "server", base, "capacity", o.KitchenCapacity, "directory", dir)
	session := ""
	for ctx.Err() == nil {
		if session == "" {
			var caps []transport.Capability
			if o.KitchenCapabilities != nil {
				caps, err = o.KitchenCapabilities(ctx)
				if err != nil {
					return err
				}
			}
			hello, err := journal.Hello(ctx, o.KitchenCapacity, caps)
			if err != nil {
				return err
			}
			var response api.ClientConnectResponse
			err = c.post(ctx, api.ClientConnectPath, api.ClientConnectRequest{Version: api.ClientProtocolVersion, Mode: "kitchen", Kitchen: &hello}, &response, callTimeout)
			if err == nil {
				if response.Mode != "kitchen" || response.Kitchen == nil || response.Lease == "" {
					return fmt.Errorf("server did not grant a kitchen connection")
				}
				session = response.Lease
				if o.KitchenConnected != nil {
					o.KitchenConnected(kitchenAdmissionGateway{client: c, session: session})
				}
			} else if !transient(err) {
				return err
			}
		}
		if session != "" {
			ready := false
			if o.KitchenReconcile != nil {
				if err := o.KitchenReconcile(ctx, journal); err == nil {
					ready = true
				} else {
					c.log.Warn("kitchen reconciliation holds dispatch", "error", err)
				}
			}
			req, err := journal.Request(ctx, ready)
			if err != nil {
				return err
			}
			if execution != nil {
				req.Capabilities, err = execution.capabilities(ctx)
				if err != nil {
					return err
				}
			}
			var out transport.SyncResponse
			err = c.post(ctx, api.ClientRoute(session, "kitchen/sync"), req, &out, callTimeout)
			if err != nil {
				session = ""
				c.log.Warn("kitchen connection unavailable; active work continues with local buffering", "error", err)
				if !transient(err) && !refusedWith(err, api.LeaseEnded) {
					return err
				}
			} else {
				if err := journal.Acknowledge(ctx, out.Uploaded); err != nil {
					return err
				}
				if err := journal.Receive(ctx, out.Envelopes, c.now().UTC()); err != nil {
					return err
				}
				if len(out.MissingReceipts) != 0 {
					c.log.Warn("server is missing retained command receipts; dispatch held")
				}
				if execution != nil && out.Reconciled {
					execution.cleanup(ctx)
				}
				if (out.Reconciled || len(out.Envelopes) != 0) && o.KitchenReceived != nil {
					o.KitchenReceived(journal)
				}
			}
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return nil
}

type kitchenAdmissionGateway struct {
	client  *Client
	session string
}

func (g kitchenAdmissionGateway) Admit(ctx context.Context, request control.AdmissionRequest) (control.Admission, error) {
	var out control.Admission
	err := g.client.post(ctx, api.ClientRoute(g.session, "kitchen/admit"), request, &out, callTimeout)
	return out, err
}

func (g kitchenAdmissionGateway) Complete(ctx context.Context, outcome control.Outcome) error {
	return g.client.post(ctx, api.ClientRoute(g.session, "kitchen/outcome"), outcome, &api.MutationResponse{}, callTimeout)
}

func (g kitchenAdmissionGateway) Reconcile(ctx context.Context, proof control.Reconciliation) error {
	return g.client.post(ctx, api.ClientRoute(g.session, "kitchen/reconcile"), proof, &api.MutationResponse{}, callTimeout)
}

func (g kitchenAdmissionGateway) Cleanup(ctx context.Context, id state.OrderID, cleaner retention.Cleaner) (retention.Status, error) {
	return retention.RemoteCleanup(ctx, g.client.http, g.client.base+api.ClientRoute(g.session, "kitchen/cleanup"), id, cleaner)
}
