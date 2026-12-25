package wasmhost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const (
	wsInboxCap        = 128
	wsOutboxCap       = 128
	wsMaxRecvTimeout  = 10 * time.Millisecond
	wsStatusOK        = byte(0)
	wsStatusTimeout   = byte(1)
	wsStatusClosed    = byte(2)
	wsStatusError     = byte(3)
	wsMsgTypeText     = byte(1)
	wsMsgTypeBinary   = byte(2)
)

type wsInbound struct {
	msgType byte
	payload []byte
	closed  bool
	err     error
}

type wsOutbound struct {
	msgType websocket.MessageType
	payload []byte
}

type wsConn struct {
	id     int64
	conn   *websocket.Conn
	inbox  chan wsInbound
	outbox chan wsOutbound
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

func (c *wsConn) close(code websocket.StatusCode, reason string) {
	c.once.Do(func() {
		if code != 0 {
			_ = c.conn.Close(code, reason)
		} else {
			_ = c.conn.Close(websocket.StatusNormalClosure, reason)
		}
		c.cancel()
		close(c.done)
	})
}

type wsManager struct {
	mu       sync.RWMutex
	nextID   atomic.Int64
	conns    map[int64]*wsConn
	policy   *SecurityPolicy
	onNotify func()
}

func newWSManager(policy *SecurityPolicy, onNotify func()) *wsManager {
	return &wsManager{
		conns:    make(map[int64]*wsConn),
		policy:   policy,
		onNotify: onNotify,
	}
}

func (m *wsManager) connect(ctx context.Context, rawURL string, headers map[string]string, timeoutMS int) (int64, error) {
	if _, err := m.policy.ValidateURL(rawURL, true); err != nil {
		return 0, err
	}
	timeout := 10 * time.Second
	if timeoutMS > 0 {
		timeout = time.Duration(timeoutMS) * time.Millisecond
	}
	dialCtx, dialCancel := context.WithTimeout(ctx, timeout)
	defer dialCancel()

	hdr := make(http.Header)
	for k, v := range headers {
		hdr.Set(k, v)
	}
	httpClient := m.policy.NewHTTPClient(timeout)
	conn, _, err := websocket.Dial(dialCtx, rawURL, &websocket.DialOptions{
		HTTPClient: httpClient,
		HTTPHeader: hdr,
	})
	if err != nil {
		return 0, fmt.Errorf("ws dial failed: %w", err)
	}
	conn.SetReadLimit(4 * 1024 * 1024)

	runCtx, runCancel := context.WithCancel(context.Background())
	id := m.nextID.Add(1)
	wc := &wsConn{
		id:     id,
		conn:   conn,
		inbox:  make(chan wsInbound, wsInboxCap),
		outbox: make(chan wsOutbound, wsOutboxCap),
		cancel: runCancel,
		done:   make(chan struct{}),
	}

	m.mu.Lock()
	m.conns[id] = wc
	m.mu.Unlock()

	go m.readerLoop(runCtx, wc)
	go m.writerLoop(runCtx, wc)
	return id, nil
}

func (m *wsManager) readerLoop(ctx context.Context, wc *wsConn) {
	defer func() {
		wc.close(websocket.StatusNormalClosure, "")
		if m.onNotify != nil {
			m.onNotify()
		}
	}()
	for {
		mt, data, err := wc.conn.Read(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			in := wsInbound{closed: true, err: err}
			select {
			case wc.inbox <- in:
			default:
			}
			if m.onNotify != nil {
				m.onNotify()
			}
			return
		}
		bType := wsMsgTypeBinary
		if mt == websocket.MessageText {
			bType = wsMsgTypeText
		}
		select {
		case wc.inbox <- wsInbound{msgType: bType, payload: data}:
		case <-ctx.Done():
			return
		}
		if m.onNotify != nil {
			m.onNotify()
		}
	}
}

func (m *wsManager) writerLoop(ctx context.Context, wc *wsConn) {
	for {
		select {
		case msg := <-wc.outbox:
			writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := wc.conn.Write(writeCtx, msg.msgType, msg.payload)
			cancel()
			if err != nil {
				wc.close(websocket.StatusInternalError, "write error")
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

func (m *wsManager) send(connID int64, msgType int32, payload []byte) int32 {
	m.mu.RLock()
	wc, ok := m.conns[connID]
	m.mu.RUnlock()
	if !ok {
		return -1
	}
	mt := websocket.MessageBinary
	if msgType == int32(wsMsgTypeText) {
		mt = websocket.MessageText
	}
	cp := make([]byte, len(payload))
	copy(cp, payload)
	select {
	case wc.outbox <- wsOutbound{msgType: mt, payload: cp}:
		return 0
	case <-wc.done:
		return -2
	default:
		return -3
	}
}

// recv returns [status:1B][msg_type:1B][payload] with timeout capped at 10ms.
func (m *wsManager) recv(connID int64, timeoutMS int32) []byte {
	m.mu.RLock()
	wc, ok := m.conns[connID]
	m.mu.RUnlock()
	if !ok {
		return []byte{wsStatusError, 0}
	}
	wait := time.Duration(timeoutMS) * time.Millisecond
	if wait < 0 {
		wait = 0
	}
	if wait > wsMaxRecvTimeout {
		wait = wsMaxRecvTimeout
	}
	select {
	case in := <-wc.inbox:
		return encodeWSInbound(in)
	default:
	}
	if wait == 0 {
		select {
		case <-wc.done:
			return []byte{wsStatusClosed, 0}
		default:
			return []byte{wsStatusTimeout, 0}
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case in := <-wc.inbox:
		return encodeWSInbound(in)
	case <-wc.done:
		return []byte{wsStatusClosed, 0}
	case <-timer.C:
		return []byte{wsStatusTimeout, 0}
	}
}

func encodeWSInbound(in wsInbound) []byte {
	if in.closed {
		if in.err != nil {
			msg := []byte(in.err.Error())
			out := make([]byte, 2+len(msg))
			out[0] = wsStatusClosed
			out[1] = 0
			copy(out[2:], msg)
			return out
		}
		return []byte{wsStatusClosed, 0}
	}
	out := make([]byte, 2+len(in.payload))
	out[0] = wsStatusOK
	out[1] = in.msgType
	copy(out[2:], in.payload)
	return out
}

func (m *wsManager) closeConn(connID int64, code int32, reason string) int32 {
	m.mu.Lock()
	wc, ok := m.conns[connID]
	if ok {
		delete(m.conns, connID)
	}
	m.mu.Unlock()
	if !ok {
		return -1
	}
	wc.close(websocket.StatusCode(code), reason)
	return 0
}

func (m *wsManager) closeAll() {
	m.mu.Lock()
	list := make([]*wsConn, 0, len(m.conns))
	for _, wc := range m.conns {
		list = append(list, wc)
	}
	m.conns = make(map[int64]*wsConn)
	m.mu.Unlock()
	for _, wc := range list {
		wc.close(websocket.StatusGoingAway, "plugin shutdown")
	}
}
