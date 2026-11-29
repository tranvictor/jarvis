package holdings

import (
	"bytes"
	"context"
	"math/rand"
	"os"
	"time"

	"github.com/tranvictor/jarvis/kyber"
	"github.com/tranvictor/jarvis/ui"
)

// Watch redraws the book as prices move. It returns when ctx is cancelled.
func Watch(ctx context.Context, _ ui.UI, l *Loader, b *Book) error {
	screen := newLiveScreen(os.Stdout)
	if screen.cursor {
		if rows, cols := screen.measure(); rows > 0 && cols > 0 {
			screen.enter()
			defer screen.leave()
		} else {
			screen.cursor = false
		}
	}

	var keys <-chan byte
	if screen.cursor {
		restore, ch := readWatchKeys()
		if restore != nil {
			defer restore()
			keys = ch
		}
	}

	b.Live = true
	painted := false
	paint := func() {
		var frame bytes.Buffer
		view := ui.NewTerminalUIWithWriter(&frame, screen.cursor)
		if _, cols := screen.measure(); cols > 1 {
			view.LimitWidth(cols - 1)
		}
		Render(view, b)
		screen.paint(frame.String())
		painted = true
	}

	var sock *kyber.MarketSocket
	var current []string
	backoff := time.Second
	var retryAt time.Time
	refresh := time.NewTicker(60 * time.Second)
	draw := time.NewTicker(200 * time.Millisecond)
	defer refresh.Stop()
	defer draw.Stop()
	defer func() {
		if sock != nil {
			sock.Close()
		}
	}()

	dirty := true
	resub := true
	paint()
	dirty = false

	for {
		if sock == nil && !time.Now().Before(retryAt) {
			s, err := l.Client.OpenMarketSocket(ctx)
			if err != nil {
				b.LiveNote = "reconnecting"
				retryAt = time.Now().Add(withJitter(backoff))
				backoff = nextBackoff(backoff)
				dirty = true
			} else {
				sock = s
				current = nil
				backoff = time.Second
				b.LiveNote = ""
				resub = true
			}
		}
		if sock != nil && resub {
			want := streamsFor(b)
			if !sameStreams(current, want) {
				if len(current) > 0 {
					_ = sock.Unsubscribe(current)
				}
				if err := sock.Subscribe(want); err != nil {
					b.LiveNote = "subscribe failed"
					sock.Close()
					sock = nil
					current = nil
					retryAt = time.Now().Add(withJitter(backoff))
					backoff = nextBackoff(backoff)
				} else {
					current = want
					b.LiveNote = ""
				}
			}
			resub = false
			dirty = true
		}

		var evCh <-chan kyber.MarketEvent
		if sock != nil {
			evCh = sock.Events
		}
		select {
		case <-ctx.Done():
			if !painted {
				paint()
			}
			return nil
		case key, ok := <-keys:
			if !ok {
				keys = nil
				continue
			}
			moved, quit := screen.applyKey(key)
			if quit {
				if !painted {
					paint()
				}
				return nil
			}
			if moved {
				paint()
				dirty = false
			}
		case ev, ok := <-evCh:
			if !ok || ev.Err != nil {
				if sock != nil {
					sock.Close()
				}
				sock = nil
				current = nil
				b.LiveNote = "reconnecting"
				retryAt = time.Now().Add(withJitter(backoff))
				backoff = nextBackoff(backoff)
				dirty = true
				continue
			}
			if b.Apply(ev) {
				dirty = true
			}
			if ev.Kind == "status" && ev.Degraded {
				_ = l.RefreshMarket(ctx, b)
				dirty = true
			}
		case <-refresh.C:
			if err := l.Refresh(ctx, b); err != nil {
				b.LiveNote = "balance refresh failed"
			}
			resub = true
			dirty = true
		case <-draw.C:
			if dirty {
				paint()
				dirty = false
			}
		}
	}
}

func nextBackoff(d time.Duration) time.Duration {
	d *= 2
	if d > 30*time.Second {
		return 30 * time.Second
	}
	if d < time.Second {
		return time.Second
	}
	return d
}

func withJitter(d time.Duration) time.Duration {
	j := time.Duration(rand.Intn(250)) * time.Millisecond
	return d + j
}
