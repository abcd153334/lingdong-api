package contract

import "sync"

// Hub 只广播「契约变了」的信号；客户端据此带 ETag 重取，不在这里传契约体。
type Hub struct {
	mu      sync.Mutex
	clients map[chan struct{}]struct{}
}

var defaultHub = &Hub{clients: map[chan struct{}]struct{}{}}

// Subscribe 返回一个变更信号通道与退订函数。
func Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	defaultHub.mu.Lock()
	defaultHub.clients[ch] = struct{}{}
	defaultHub.mu.Unlock()
	return ch, func() {
		defaultHub.mu.Lock()
		delete(defaultHub.clients, ch)
		defaultHub.mu.Unlock()
	}
}

// Broadcast 通知本机所有 SSE 连接。
func Broadcast() {
	defaultHub.mu.Lock()
	defer defaultHub.mu.Unlock()
	for ch := range defaultHub.clients {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
