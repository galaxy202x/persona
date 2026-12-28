package bot

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
)

const (
	defaultPing   = 2 * time.Minute
	minPing       = 10 * time.Second
	maxPing       = 600 * time.Second
	pongGrace     = 5 * time.Second
	minBackoff    = 2 * time.Second
	maxBackoff    = time.Minute
	endpointWait  = 15 * time.Second
	handshakeWait = 15 * time.Second

	maxCombinedBytes     = 16 << 20
	maxParts             = 1024
	partialTTL           = 10 * time.Second
	partialMaxAge        = 2 * time.Minute
	maxPartialTotalBytes = 32 << 20
	maxPartialMessages   = 64
)

// PayloadHandler processes one assembled data-frame payload and returns the card data to acknowledge
// (nil for events). A non-nil error asks the platform to redeliver the frame.
type PayloadHandler func(ctx context.Context, payload []byte) ([]byte, error)

type connection struct {
	cfg    config
	handle PayloadHandler

	mu        sync.Mutex
	ping      time.Duration
	parts     map[string]*partialFrame
	partBytes int
}

type partialFrame struct {
	bufs      [][]byte
	bytes     int
	at        time.Time
	createdAt time.Time
}

func newConnection(cfg config, handle PayloadHandler) *connection {
	ping := defaultPing
	if cfg.pingInterval > 0 {
		ping = cfg.pingInterval
	}
	return &connection{cfg: cfg, handle: handle, ping: ping, parts: map[string]*partialFrame{}}
}

// Run keeps the connection up until ctx ends. It returns nil on cancellation.
func (c *connection) Run(ctx context.Context) error {
	backoff := minBackoff
	for ctx.Err() == nil {
		started := c.cfg.now()
		err := c.runOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		wait := c.reconnectWait(err, backoff)
		c.cfg.logf("lark bot: connection ended: %v; reconnecting in %s", err, wait)
		if waitErr := c.cfg.wait(ctx, wait); waitErr != nil {
			return nil
		}
		if c.cfg.now().Sub(started) > time.Minute {
			backoff = minBackoff
		} else {
			backoff = min(backoff*2, maxBackoff)
		}
	}
	return nil
}

func (c *connection) reconnectWait(err error, backoff time.Duration) time.Duration {
	var rateErr *larkauth.Error
	if errors.As(err, &rateErr) && rateErr.Kind == larkauth.ErrKindRateLimited && rateErr.RetryAfter > 0 {
		backoff = max(backoff, rateErr.RetryAfter)
	}
	return backoff + time.Duration(rand.Int64N(int64(time.Second)))
}

func (c *connection) runOnce(ctx context.Context) error {
	ectx, cancel := context.WithTimeout(ctx, endpointWait)
	endpoint, err := c.cfg.platform.Endpoint(ectx)
	cancel()
	if err != nil {
		return err
	}

	u, err := validateEndpoint(c.cfg.domain, endpoint.URL)
	if err != nil {
		return err
	}
	serviceID, _ := strconv.ParseInt(u.Query().Get("service_id"), 10, 32)

	dctx, dcancel := context.WithTimeout(ctx, handshakeWait)
	ws, _, err := websocket.Dial(dctx, u.String(), &websocket.DialOptions{})
	dcancel()
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(maxCombinedBytes)

	c.mu.Lock()
	clear(c.parts)
	c.partBytes = 0
	c.setPingLocked(endpoint.ClientConfig.PingInterval)
	c.mu.Unlock()

	cctx, stop := context.WithCancel(ctx)
	defer stop()

	var writeMu sync.Mutex
	writeFrame := func(f *botcodec.Frame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		wctx, wcancel := context.WithTimeout(cctx, 10*time.Second)
		defer wcancel()
		return ws.Write(wctx, websocket.MessageBinary, f.Marshal())
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c.mu.Lock()
			pingEvery := c.ping
			c.mu.Unlock()
			ping := &botcodec.Frame{
				Service: int32(serviceID), Method: botcodec.FrameControl,
				Headers: []botcodec.Header{{Key: "type", Value: "ping"}},
			}
			if err := writeFrame(ping); err != nil {
				stop()
				return
			}
			c.sweep()
			timer := time.NewTimer(pingEvery)
			select {
			case <-cctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()

	defer func() {
		stop()
		wg.Wait()
	}()

	for {
		c.mu.Lock()
		pingEvery := c.ping
		c.mu.Unlock()
		rctx, rcancel := context.WithTimeout(cctx, 2*pingEvery+pongGrace)
		typ, data, err := ws.Read(rctx)
		rcancel()
		if err != nil {
			if cctx.Err() != nil && ctx.Err() == nil {
				return errors.New("pong timeout")
			}
			return err
		}
		if typ != websocket.MessageBinary {
			continue
		}
		f, err := botcodec.UnmarshalFrame(data)
		if err != nil {
			continue
		}
		switch f.Method {
		case botcodec.FrameControl:
			if f.Header("type") == "pong" && len(f.Payload) > 0 {
				var cfg struct {
					PingInterval int `json:"PingInterval"`
				}
				if json.Unmarshal(f.Payload, &cfg) == nil {
					c.mu.Lock()
					c.setPingLocked(cfg.PingInterval)
					c.mu.Unlock()
				}
			}
		case botcodec.FrameData:
			if f.Header("type") != "event" && f.Header("type") != "card" {
				continue
			}
			payload := f.Payload
			if sum, ok := f.HeaderInt("sum"); ok && sum > 1 {
				seq, seqOK := f.HeaderInt("seq")
				if !seqOK {
					continue
				}
				assembled, complete := c.assemble(f.Header("message_id"), sum, seq, payload)
				if !complete {
					continue
				}
				payload = assembled
			}
			start := c.cfg.now()
			data, handlerErr := c.handle(cctx, payload)
			c.answer(cctx, writeFrame, f, data, handlerErr, c.cfg.now().Sub(start))
		}
	}
}

// answer writes the platform acknowledgement frame. A handler error is answered with code 500 so Feishu
// redelivers; only confirmed host handling gets code 200.
func (c *connection) answer(ctx context.Context, writeFrame func(*botcodec.Frame) error, f *botcodec.Frame, data []byte, handlerErr error, elapsed time.Duration) {
	code := 200
	if handlerErr != nil {
		code = 500
		c.cfg.logf("lark bot: event not confirmed: %v", handlerErr)
	}
	resp, _ := json.Marshal(struct {
		Code    int               `json:"code"`
		Headers map[string]string `json:"headers"`
		Data    []byte            `json:"data"`
	}{Code: code, Data: data})

	out := *f
	out.Headers = append(append([]botcodec.Header(nil), f.Headers...),
		botcodec.Header{Key: "biz_rt", Value: strconv.FormatInt(elapsed.Milliseconds(), 10)})
	out.Payload = resp
	if err := writeFrame(&out); err != nil && ctx.Err() == nil {
		c.cfg.logf("lark bot: write ack: %v", err)
	}
}

func (c *connection) setPingLocked(seconds int) {
	if c.cfg.pingInterval > 0 {
		c.ping = c.cfg.pingInterval
		return
	}
	if seconds <= 0 {
		return
	}
	d := time.Duration(seconds) * time.Second
	d = max(min(d, maxPing), minPing)
	c.ping = d
}

// validateEndpoint ensures the WebSocket URL stays on the app's API origin: https requires wss and a host
// inside the platform's cloud suffix; http test origins require the same host.
func validateEndpoint(apiDomain, rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "wss" && u.Scheme != "ws") || u.Hostname() == "" {
		return nil, errors.New("invalid long-connection endpoint url")
	}
	api, err := url.Parse(strings.TrimSpace(apiDomain))
	if err != nil || api.Hostname() == "" {
		return nil, errors.New("invalid api domain")
	}
	wsHost := strings.ToLower(u.Hostname())
	apiHost := strings.ToLower(api.Hostname())
	if api.Scheme == "https" {
		if u.Scheme != "wss" {
			return nil, errors.New("refusing plaintext ws endpoint from https origin")
		}
		if !hostAllowed(wsHost, apiHost) {
			return nil, errors.New("endpoint host outside the api origin")
		}
		return u, nil
	}
	if wsHost != apiHost {
		return nil, errors.New("cross-host endpoint for an http origin")
	}
	return u, nil
}

func hostAllowed(wsHost, apiHost string) bool {
	if apiHost == "open.feishu.cn" || apiHost == "open.larksuite.com" {
		cloud := strings.TrimPrefix(apiHost, "open.")
		return wsHost == cloud || strings.HasSuffix(wsHost, "."+cloud)
	}
	return wsHost == apiHost || strings.HasSuffix(wsHost, "."+apiHost)
}

// assemble collects one split message and returns the payload once every part arrived.
func (c *connection) assemble(id string, sum, seq int, part []byte) ([]byte, bool) {
	if id == "" || sum < 2 || sum > maxParts || seq < 0 || seq >= sum {
		return nil, false
	}
	now := c.cfg.now()
	c.mu.Lock()
	defer c.mu.Unlock()

	if p := c.parts[id]; p != nil && now.Sub(p.createdAt) > partialMaxAge {
		c.dropLocked(id)
	}
	for other, p := range c.parts {
		if other != id && (now.Sub(p.at) > partialTTL || now.Sub(p.createdAt) > partialMaxAge) {
			c.dropLocked(other)
		}
	}
	if part == nil {
		part = []byte{}
	}
	p := c.parts[id]
	messageBytes := len(part)
	if p != nil && len(p.bufs) == sum {
		messageBytes = p.bytes - len(p.bufs[seq]) + len(part)
	}
	total := c.partBytes + messageBytes
	if p == nil {
		total += len(id)
	} else {
		total -= p.bytes
	}
	if messageBytes > maxCombinedBytes || total > maxPartialTotalBytes {
		c.dropLocked(id)
		return nil, false
	}
	if p == nil {
		if len(c.parts) >= maxPartialMessages {
			return nil, false
		}
		p = &partialFrame{bufs: make([][]byte, sum), createdAt: now}
		c.parts[id] = p
	} else if len(p.bufs) != sum {
		p.bufs = make([][]byte, sum)
	}
	p.bufs[seq] = append([]byte{}, part...)
	p.bytes = messageBytes
	p.at = now
	c.partBytes = total

	for _, b := range p.bufs {
		if b == nil {
			return nil, false
		}
	}
	combined := make([]byte, 0, p.bytes)
	for _, b := range p.bufs {
		combined = append(combined, b...)
	}
	c.dropLocked(id)
	return combined, true
}

func (c *connection) dropLocked(id string) {
	if p := c.parts[id]; p != nil {
		c.partBytes -= p.bytes + len(id)
		delete(c.parts, id)
	}
}

func (c *connection) sweep() {
	now := c.cfg.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, p := range c.parts {
		if now.Sub(p.at) > partialTTL || now.Sub(p.createdAt) > partialMaxAge {
			c.dropLocked(id)
		}
	}
}
