package server

import (
	"encoding/json"
	"sync"

	"github.com/oto1720/hv/internal/model"
)

// clientBuffer is how many deltas a client may lag before it is dropped.
const clientBuffer = 256

// Hub fans deltas out to SSE clients. Publish never blocks: a client whose
// buffer is full is disconnected, and reconnects by re-reading the snapshot.
type Hub struct {
	mu      sync.Mutex
	clients map[*client]struct{}
}

type client struct {
	session string // "" = all sessions
	ch      chan []byte
}

func NewHub() *Hub { return &Hub{clients: map[*client]struct{}{}} }

func (h *Hub) subscribe(session string) *client {
	c := &client{session: session, ch: make(chan []byte, clientBuffer)}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	return c
}

func (h *Hub) unsubscribe(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		close(c.ch)
	}
}

// Publish sends d to every client watching its session.
func (h *Hub) Publish(d model.Delta) {
	msg, err := json.Marshal(d)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if c.session != "" && c.session != d.SessionID {
			continue
		}
		select {
		case c.ch <- msg:
		default:
			delete(h.clients, c)
			close(c.ch)
		}
	}
}
