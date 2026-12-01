package main

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jsandas/minecraft-bedrock-broadcast-relay/nethernet"
)

const (
	serverOne = "one"
	serverTwo = "two"
)

func TestHandleRequestAdvertisesEveryFreshServer(t *testing.T) {
	r, client := newTestRelay(t)
	now := time.Now()
	r.backends = []*nnBackend{
		{name: serverOne, id: 101, data: []byte{1}, online: true, lastSeen: now},
		{name: serverTwo, id: 202, data: []byte{2}, online: true, lastSeen: now},
		{name: "stale", id: 303, data: []byte{3}, online: true, lastSeen: now.Add(-r.cfg.NNTTL - time.Second)},
	}

	r.handleRequest(client.LocalAddr().(*net.UDPAddr))

	seen := make(map[uint64][]byte)
	for range 2 {
		packet := readPacket(t, client)
		seen[packet.SenderID] = packet.ApplicationData
	}
	if string(seen[101]) != string([]byte{1}) || string(seen[202]) != string([]byte{2}) {
		t.Fatalf("unexpected responses: %+v", seen)
	}
	assertNoPacket(t, client)
}

func TestHandleClientMessageRoutesByRecipientNetworkID(t *testing.T) {
	r, _ := newTestRelay(t)
	oneConn := listenUDP(t)
	twoConn := listenUDP(t)
	now := time.Now()
	one := &nnBackend{
		name: serverOne, id: 101, addr: oneConn.LocalAddr().(*net.UDPAddr),
		online: true, lastSeen: now, clients: make(map[uint64]*client),
	}
	two := &nnBackend{
		name: serverTwo, id: 202, addr: twoConn.LocalAddr().(*net.UDPAddr),
		online: true, lastSeen: now, clients: make(map[uint64]*client),
	}
	r.backends = []*nnBackend{one, two}
	from := &net.UDPAddr{IP: net.ParseIP("192.0.2.50"), Port: 50000}
	message := &nethernet.Packet{
		ID: nethernet.IDMessage, SenderID: 55, RecipientID: 202, Data: "CONNECTREQUEST test",
	}

	r.handleClientMessage(from, message, "CONNECTREQUEST")

	packet := readPacket(t, twoConn)
	if packet.SenderID != 55 || packet.RecipientID != 202 || packet.Data != message.Data {
		t.Fatalf("unexpected packet: %+v", packet)
	}
	if one.clients[55] != nil || two.clients[55].addr.String() != from.String() {
		t.Fatalf("client was associated with the wrong backend")
	}
	assertNoPacket(t, oneConn)
}

func TestHandleClientMessageDropsAmbiguousNetworkID(t *testing.T) {
	r, clientConn := newTestRelay(t)
	oneConn := listenUDP(t)
	twoConn := listenUDP(t)
	now := time.Now()
	r.backends = []*nnBackend{
		{name: serverOne, id: 101, addr: oneConn.LocalAddr().(*net.UDPAddr), online: true, lastSeen: now, clients: make(map[uint64]*client)},
		{name: serverTwo, id: 101, addr: twoConn.LocalAddr().(*net.UDPAddr), online: true, lastSeen: now, clients: make(map[uint64]*client)},
	}

	r.handleClientMessage(
		clientConn.LocalAddr().(*net.UDPAddr),
		&nethernet.Packet{ID: nethernet.IDMessage, SenderID: 55, RecipientID: 101, Data: "Ping"},
		"Ping",
	)

	assertNoPacket(t, oneConn)
	assertNoPacket(t, twoConn)
}

func TestHandleBackendMessageUsesServerPublicIP(t *testing.T) {
	r, clientConn := newTestRelay(t)
	backend := &nnBackend{
		name:     serverOne,
		publicIP: "198.51.100.20",
		clients: map[uint64]*client{
			55: {addr: clientConn.LocalAddr().(*net.UDPAddr), last: time.Now()},
		},
	}

	data := "CANDIDATEADD 55 candidate:1 1 udp 2122260223 10.0.0.2 19132 typ host generation 0"
	r.handleBackendMessage(
		backend,
		&nethernet.Packet{ID: nethernet.IDMessage, SenderID: 101, RecipientID: 55, Data: data},
		"CANDIDATEADD",
	)

	packet := readPacket(t, clientConn)
	if !strings.Contains(packet.Data, "198.51.100.20") || strings.Contains(packet.Data, "10.0.0.2") {
		t.Fatalf("candidate was not rewritten: %q", packet.Data)
	}
}

func TestPollBackendsQueriesEveryServer(t *testing.T) {
	r, _ := newTestRelay(t)
	oneConn := listenUDP(t)
	twoConn := listenUDP(t)
	r.cfg.PingInterval = time.Hour
	r.backends = []*nnBackend{
		{
			name:       serverOne,
			remoteAddr: oneConn.LocalAddr().String(),
			clients:    make(map[uint64]*client),
		},
		{
			name:       serverTwo,
			remoteAddr: twoConn.LocalAddr().String(),
			clients:    make(map[uint64]*client),
		},
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		r.pollBackends(stop)
		close(done)
	}()

	for _, conn := range []*net.UDPConn{oneConn, twoConn} {
		packet := readPacket(t, conn)
		if packet.ID != nethernet.IDRequest || packet.SenderID != r.relayID {
			t.Fatalf("unexpected poll packet: %+v", packet)
		}
	}
	close(stop)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("poller did not stop")
	}
}

func newTestRelay(t *testing.T) (*relay, *net.UDPConn) {
	t.Helper()
	relayConn := listenUDP(t)
	client := listenUDP(t)
	return &relay{
		cfg: Config{
			NNTTL: 15 * time.Second,
		},
		conn:    relayConn,
		relayID: 999,
	}, client
}

func listenUDP(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func readPacket(t *testing.T, conn *net.UDPConn) *nethernet.Packet {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 65535)
	n, _, err := conn.ReadFromUDP(buf)
	if err != nil {
		t.Fatal(err)
	}
	packet, err := nethernet.Unmarshal(buf[:n])
	if err != nil {
		t.Fatal(err)
	}
	return packet
}

func assertNoPacket(t *testing.T, conn *net.UDPConn) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	if _, _, err := conn.ReadFromUDP(buf); err == nil {
		t.Fatal("unexpected packet")
	} else {
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("unexpected read error: %v", err)
		}
	}
}
