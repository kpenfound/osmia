package kitchenfixture

import (
	"io"
	"net"
	"net/url"
	"sync"
	"time"
)

// Network forwards TCP streams at a stable address across service restarts and explicit outages.
type Network struct {
	mu          sync.Mutex
	target      string
	offline     bool
	listener    net.Listener
	connections map[net.Conn]bool
}

func newNetwork(target string) (*Network, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	n := &Network{listener: listener, connections: map[net.Conn]bool{}}
	n.Route(target, false)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go n.forward(conn)
		}
	}()
	return n, nil
}

// Address is the stable client endpoint used for its durable per-server directory.
func (n *Network) Address() string { return "http://" + n.listener.Addr().String() }

// Route retargets the network boundary and drops established streams during an outage.
func (n *Network) Route(target string, offline bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	u, _ := url.Parse(target)
	n.target = u.Host
	n.offline = offline
	if offline {
		for conn := range n.connections {
			conn.Close()
		}
	}
}

func (n *Network) forward(client net.Conn) {
	defer client.Close()
	n.mu.Lock()
	target, offline := n.target, n.offline
	n.mu.Unlock()
	if offline {
		return
	}
	server, err := net.DialTimeout("tcp", target, time.Second)
	if err != nil {
		return
	}
	defer server.Close()
	n.mu.Lock()
	if n.offline {
		n.mu.Unlock()
		return
	}
	n.connections[client], n.connections[server] = true, true
	n.mu.Unlock()
	defer func() { n.mu.Lock(); delete(n.connections, client); delete(n.connections, server); n.mu.Unlock() }()
	copied := make(chan struct{})
	go func() { io.Copy(client, server); client.Close(); close(copied) }()
	io.Copy(server, client)
	server.Close()
	<-copied
}

// Close releases the listener and every fixture-owned connection.
func (n *Network) Close() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.offline = true
	for conn := range n.connections {
		conn.Close()
	}
	return n.listener.Close()
}
