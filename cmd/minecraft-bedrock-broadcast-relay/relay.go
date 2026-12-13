// Command minecraft-bedrock-broadcast-relay answers NetherNet LAN discovery requests on behalf of a
// backend that is reachable by unicast but cannot broadcast, and forwards the
// WebRTC signaling messages between LAN clients and that backend.
package main

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jsandas/minecraft-bedrock-broadcast-relay/nethernet"
)

var (
	Version   = "main"
	CommitSHA = "none"
	BuildTime = "unknown"
)

const clientTTL = 2 * time.Minute

// nnBackend is the cached discovery state of the NetherNet backend server.
type nnBackend struct {
	sync.RWMutex
	name       string
	remoteAddr string
	publicIP   string
	data       []byte       // ResponsePacket application data (ServerData blob), relayed verbatim
	id         uint64       // backend's NetherNet network (sender) ID
	addr       *net.UDPAddr // resolved discovery address of the backend
	lastSeen   time.Time    // last time the backend answered a discovery request
	online     bool
	clients    map[uint64]*client
}

// client is a LAN client that has sent us a signaling message.
type client struct {
	addr *net.UDPAddr
	last time.Time
}

type relay struct {
	cfg      Config
	conn     *net.UDPConn
	relayID  uint64
	backends []*nnBackend
}

func randomID() uint64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		log.Fatalf("failed to generate network ID: %v", err)
	}
	return binary.LittleEndian.Uint64(b[:])
}

func getEnv(key, defaultVal string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultVal
}

func main() {
	var remoteAddr, listenAddr, publicIP, configPath string
	var pingInterval, ttl time.Duration
	showVersion := flag.Bool("version", false, "Print version information and exit")

	flag.StringVar(&configPath, "config", getEnv("NN_CONFIG_FILE", ""), "Path to a YAML relay configuration file")
	flag.StringVar(&remoteAddr, "remote", getEnv("NN_REMOTE_ADDR", "10.4.10.222:7551"), "NetherNet backend discovery address (host:port)")
	flag.StringVar(&listenAddr, "listen", getEnv("NN_LISTEN_ADDR", defaultListenAddr), "Local UDP address for NetherNet LAN discovery")
	flag.DurationVar(&pingInterval, "ping-interval", defaultPingInterval, "Interval to refresh backend server status")
	flag.DurationVar(&ttl, "ttl", defaultNNTTL, "Stop answering discovery if the backend has been silent this long")
	flag.StringVar(&publicIP, "public-ip", getEnv("NN_PUBLIC_IP", ""), "IP clients should use for the backend's WebRTC traffic; rewrites ICE candidates from the backend (empty = leave unchanged)")
	flag.Parse()

	if *showVersion {
		fmt.Printf("%s version=%s commit=%s build_time=%s\n", runtime.Version(), Version, CommitSHA, BuildTime)
		return
	}

	setFlags := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) {
		setFlags[f.Name] = true
	})

	cfg, err := resolveConfig(
		configPath,
		remoteAddr,
		listenAddr,
		publicIP,
		pingInterval,
		ttl,
		setFlags,
	)
	if err != nil {
		log.Fatalf("Invalid relay configuration: %v", err)
	}

	runNetherNet(cfg)
}

func resolveConfig(
	configPath string,
	remoteAddr string,
	listenAddr string,
	publicIP string,
	pingInterval time.Duration,
	ttl time.Duration,
	setFlags map[string]bool,
) (Config, error) {
	if configPath == "" {
		cfg := legacyConfig(remoteAddr, listenAddr, publicIP, pingInterval, ttl)
		return cfg, cfg.validate()
	}
	if setFlags["remote"] || os.Getenv("NN_REMOTE_ADDR") != "" {
		return Config{}, errors.New("NN_REMOTE_ADDR/-remote cannot be combined with -config")
	}
	if setFlags["public-ip"] || os.Getenv("NN_PUBLIC_IP") != "" {
		return Config{}, errors.New("NN_PUBLIC_IP/-public-ip cannot be combined with -config")
	}
	return loadConfig(configPath, configOverrides{
		listenAddr:   listenAddr,
		pingInterval: pingInterval,
		ttl:          ttl,
		listenSet:    setFlags["listen"] || os.Getenv("NN_LISTEN_ADDR") != "",
		pingSet:      setFlags["ping-interval"],
		ttlSet:       setFlags["ttl"],
	})
}

// runNetherNet runs the relay until interrupted.
func runNetherNet(cfg Config) {
	log.Printf("[NetherNet] Starting relay with %d server(s), listening on %s", len(cfg.Servers), cfg.NNListenAddr)

	listenAddr, err := net.ResolveUDPAddr("udp4", cfg.NNListenAddr)
	if err != nil {
		log.Fatalf("Failed to resolve listen address %s: %v", cfg.NNListenAddr, err)
	}
	conn, err := net.ListenUDP("udp4", listenAddr)
	if err != nil {
		log.Fatalf("Failed to bind UDP listener on %s: %v", cfg.NNListenAddr, err)
	}
	defer conn.Close()

	r := &relay{
		cfg:     cfg,
		conn:    conn,
		relayID: randomID(),
	}
	for _, server := range cfg.Servers {
		r.backends = append(r.backends, &nnBackend{
			name:       server.Name,
			remoteAddr: server.RemoteAddr,
			publicIP:   server.PublicIP,
			clients:    make(map[uint64]*client),
		})
	}
	stopCh := make(chan struct{})

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Println("[NetherNet] Shutting down...")
		close(stopCh)
		_ = conn.Close()
	}()

	go r.pollBackends(stopCh)

	buf := make([]byte, 65535)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-stopCh:
				return
			default:
				log.Printf("[NetherNet] Read error: %v", err)
				continue
			}
		}
		pk, err := nethernet.Unmarshal(buf[:n])
		if err != nil {
			log.Printf("[NetherNet] Ignoring undecodable packet from %s: %v", from, err)
			continue
		}
		if pk.SenderID == r.relayID {
			continue // our own broadcast/echo
		}

		switch pk.ID {
		case nethernet.IDRequest:
			r.handleRequest(from)
		case nethernet.IDResponse:
			r.handleResponse(from, pk)
		case nethernet.IDMessage:
			r.handleMessage(from, pk)
		case nethernet.IDReliable:
			r.handleReliable(from, pk)
		case nethernet.IDAck:
			r.handleAcknowledgement(from, pk)
		}
	}
}

func (r *relay) backendForAddr(from *net.UDPAddr) (*nnBackend, bool) {
	var match *nnBackend
	for _, backend := range r.backends {
		backend.RLock()
		matches := backend.addr != nil && backend.addr.IP.Equal(from.IP) && backend.addr.Port == from.Port
		backend.RUnlock()
		if !matches {
			continue
		}
		if match != nil {
			log.Printf("[NetherNet] Dropping packet from %s because multiple servers resolved to that endpoint", from)
			return nil, true
		}
		match = backend
	}
	return match, match != nil
}

func (r *relay) send(to *net.UDPAddr, pk *nethernet.Packet) {
	if _, err := r.conn.WriteToUDP(nethernet.Marshal(pk), to); err != nil {
		log.Printf("[NetherNet] Failed to send to %s: %v", to, err)
	}
}

func (r *relay) handleRequest(from *net.UDPAddr) {
	for _, backend := range r.backends {
		backend.RLock()
		data, id := backend.data, backend.id
		fresh := backend.online && time.Since(backend.lastSeen) <= r.cfg.NNTTL
		backend.RUnlock()

		if fresh && len(data) > 0 {
			// Answer as the backend (same network ID) so clients address later
			// signaling messages to the ID they discovered.
			r.send(from, &nethernet.Packet{ID: nethernet.IDResponse, SenderID: id, Version: 1, ApplicationData: data})
		}
	}
}

func (r *relay) handleResponse(from *net.UDPAddr, pk *nethernet.Packet) {
	backend, _ := r.backendForAddr(from)
	if backend == nil {
		return
	}

	appData := pk.ApplicationData
	var serverData *nethernet.ServerData
	if sd, err := nethernet.ParseServerData(appData); err != nil {
		log.Printf("[NetherNet] Could not decode server data from %q: %v (hex %x)", backend.name, err, appData)
	} else {
		serverData = sd
		// Bedrock Dedicated Server (BDS) emits false for both AcceptsOnlineAuth and AcceptsSelfSignedAuth.
		// When both are false, the Bedrock client cannot authenticate and fast-fails immediately on join
		// with error "Boat" ("Blocks from the client and server do not match").
		// Ensure auth flags are enabled so clients can connect via LAN discovery.
		if !sd.AcceptsOnlineAuth || !sd.AcceptsSelfSignedAuth {
			sd.AcceptsOnlineAuth = true
			sd.AcceptsSelfSignedAuth = true
			appData = sd.Marshal()
		}
	}

	backend.Lock()
	wasOnline := backend.online
	backend.data = appData
	backend.id = pk.SenderID
	backend.lastSeen = time.Now()
	backend.online = true
	backend.Unlock()

	if !wasOnline {
		log.Printf("[NetherNet] Backend %q at %s online (network ID %d, %d bytes of server data)", backend.name, from, pk.SenderID, len(appData))
		if serverData != nil {
			log.Printf("[NetherNet] Server data: %+v", *serverData)
		}
	}
}

// handleMessage forwards signaling messages between clients and the backend.
// Packets are not signed per sender, so they are forwarded with their original
// sender and recipient IDs; the backend learns client IDs as reachable via the
// relay's address, and replies come back here to be routed by recipient ID.
func (r *relay) handleMessage(from *net.UDPAddr, pk *nethernet.Packet) {
	kind, _, _ := strings.Cut(pk.Data, " ")
	if len(kind) > 20 {
		kind = kind[:20]
	}

	if backend, configured := r.backendForAddr(from); configured {
		if backend != nil {
			r.handleBackendMessage(backend, pk, kind)
		}
		return
	}
	r.handleClientMessage(from, pk, kind)
}

// handleReliable forwards a version 1 reliable signaling packet and the embedded
// MessagePacket. The relay unwraps only for routing metadata; the packet is
// otherwise relayed intact so the recipient can acknowledge its nonce and sequence.
func (r *relay) handleReliable(from *net.UDPAddr, pk *nethernet.Packet) {
	if backend, configured := r.backendForAddr(from); configured {
		if backend == nil {
			return
		}
		backend.RLock()
		c := backend.clients[pk.ReliableID]
		backend.RUnlock()
		if c == nil {
			log.Printf("[NetherNet] Backend %q reliable message for unknown client %d dropped", backend.name, pk.ReliableID)
			return
		}
		r.send(c.addr, pk)
		return
	}

	var target *nnBackend
	for _, backend := range r.backends {
		backend.RLock()
		matches := backend.online &&
			time.Since(backend.lastSeen) <= r.cfg.NNTTL &&
			backend.addr != nil &&
			backend.id == pk.ReliableID
		backend.RUnlock()
		if matches {
			target = backend
			break
		}
	}
	if target == nil {
		return
	}

	target.Lock()
	target.clients[pk.SenderID] = &client{addr: from, last: time.Now()}
	backendAddr := target.addr
	target.Unlock()
	r.send(backendAddr, pk)
}

// handleAcknowledgement routes reliable packet acknowledgements to the network
// ID recorded in RecipientID/ReliableID.
func (r *relay) handleAcknowledgement(from *net.UDPAddr, pk *nethernet.Packet) {
	if backend, configured := r.backendForAddr(from); configured {
		if backend == nil {
			return
		}
		backend.RLock()
		c := backend.clients[pk.ReliableID]
		backend.RUnlock()
		if c != nil {
			r.send(c.addr, pk)
		}
		return
	}

	for _, backend := range r.backends {
		backend.RLock()
		matches := backend.online &&
			time.Since(backend.lastSeen) <= r.cfg.NNTTL &&
			backend.addr != nil &&
			backend.id == pk.ReliableID
		backendAddr := backend.addr
		backend.RUnlock()
		if matches {
			r.send(backendAddr, pk)
			return
		}
	}
}

// handleBackendMessage routes a signaling message from the backend to the
// client it is addressed to, rewriting ICE candidates if configured.
func (r *relay) handleBackendMessage(backend *nnBackend, pk *nethernet.Packet, kind string) {
	backend.RLock()
	c := backend.clients[pk.RecipientID]
	backend.RUnlock()
	if c == nil {
		log.Printf("[NetherNet] Backend %q message for unknown client %d (type %q) dropped", backend.name, pk.RecipientID, kind)
		return
	}

	data := pk.Data
	if backend.publicIP != "" {
		var n int
		if data, n = nethernet.RewriteCandidates(data, backend.publicIP); n > 0 {
			log.Printf("[NetherNet] Backend %q: rewrote %d ICE candidate(s) to %s", backend.name, n, backend.publicIP)
		}
	}
	log.Printf("[NetherNet] backend %q -> client %s: %q (%d bytes)", backend.name, c.addr, kind, len(data))
	if kind != "" && kind != "Ping" {
		log.Printf("[NetherNet]   %s", strings.ReplaceAll(strings.TrimSpace(data), "\r\n", " | "))
	}
	r.send(c.addr, &nethernet.Packet{ID: nethernet.IDMessage, SenderID: pk.SenderID, RecipientID: pk.RecipientID, Data: data})
}

// handleClientMessage records the client's address and forwards its
// signaling message to the backend.
func (r *relay) handleClientMessage(from *net.UDPAddr, pk *nethernet.Packet, kind string) {
	// Sender 0 messages are keepalives with no usable identity.
	if pk.SenderID == 0 {
		return
	}

	var target *nnBackend
	for _, backend := range r.backends {
		backend.RLock()
		matches := backend.online &&
			time.Since(backend.lastSeen) <= r.cfg.NNTTL &&
			backend.addr != nil &&
			backend.id == pk.RecipientID
		backend.RUnlock()
		if !matches {
			continue
		}
		if target != nil {
			log.Printf("[NetherNet] Client %s message to ambiguous backend network ID %d dropped", from, pk.RecipientID)
			return
		}
		target = backend
	}
	if target == nil {
		return
	}

	target.Lock()
	backendAddr := target.addr
	if !target.online || target.id != pk.RecipientID || time.Since(target.lastSeen) > r.cfg.NNTTL {
		target.Unlock()
		return
	}
	target.clients[pk.SenderID] = &client{addr: from, last: time.Now()}
	target.Unlock()

	log.Printf("[NetherNet] client %s (ID %d) -> backend %q: %q (%d bytes)", from, pk.SenderID, target.name, kind, len(pk.Data))
	r.send(backendAddr, pk)
}

// pollBackends periodically sends unicast discovery requests to every backend
// and expires idle clients.
func (r *relay) pollBackends(stopCh <-chan struct{}) {
	ticker := time.NewTicker(r.cfg.PingInterval)
	defer ticker.Stop()

	request := &nethernet.Packet{ID: nethernet.IDRequest, SenderID: r.relayID}

	poll := func() {
		for _, backend := range r.backends {
			remote, err := net.ResolveUDPAddr("udp4", backend.remoteAddr)
			if err != nil {
				log.Printf("[NetherNet] Failed to resolve backend %q at %s: %v", backend.name, backend.remoteAddr, err)
			} else {
				backend.Lock()
				backend.addr = remote
				backend.Unlock()
				r.send(remote, request)
			}

			backend.Lock()
			if backend.online && time.Since(backend.lastSeen) > r.cfg.NNTTL {
				log.Printf("[NetherNet] Backend %q at %s stopped responding", backend.name, backend.remoteAddr)
				backend.online = false
			}
			for id, c := range backend.clients {
				if time.Since(c.last) > clientTTL {
					delete(backend.clients, id)
				}
			}
			backend.Unlock()
		}
	}

	poll()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			poll()
		}
	}
}
