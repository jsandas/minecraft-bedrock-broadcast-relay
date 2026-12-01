# Minecraft Bedrock Broadcast Relay

A lightweight relay that lets one or more Minecraft Bedrock Edition servers running in isolated environments (Kubernetes clusters, Docker networks, remote VMs) show up in the **"Friends / LAN Games"** tab of local Bedrock clients (Xbox, PlayStation, Nintendo Switch, iOS, Android, Windows).

Bedrock clients find LAN games by **broadcast**, which does not cross subnets or reach pods. A relay on the clients' LAN answers the broadcast on behalf of the real server.

This relay supports the **NetherNet** transport (WebRTC), the default for Bedrock dedicated servers since 26.50. RakNet was removed in 26.60, and an earlier RakNet relay that lived in this repository was removed because it was never verified to work.

---

## How it works

NetherNet LAN discovery and signaling both run over UDP port `7551`. The actual game data then flows over a WebRTC connection (ICE/DTLS/SCTP) **directly between the client and the server**. The relay never carries game traffic.

```
  LAN                                                         Remote network / Kubernetes
  [Bedrock Client] --1. broadcast request (7551)--> [Relay] --2. unicast request (7551)--> [Server / LB]
  [Bedrock Client] <--3. cached response ---------- [Relay] <-- response (polled, cached)--
  [Bedrock Client] <==4. signaling (offer/answer/ICE) via Relay <==> Server (7551) ==>
  [Bedrock Client] <================ 5. WebRTC game traffic (direct UDP) ================> [Server / LB]
```

1. **Poller:** the relay periodically sends a unicast discovery request to every configured backend (port `7551`) and independently caches each response (server name, player count, version, nonce, ...).
2. **Responder:** when a client broadcasts a discovery request on the LAN, the relay sends one response per fresh backend, using each **backend's network ID**. A backend is no longer advertised after its configured TTL expires.
3. **Signaling forwarder:** when a client joins, its WebRTC offer and ICE candidates (`CONNECTREQUEST`, `CANDIDATEADD`) are forwarded to the backend selected by the network ID advertised during discovery. The backend's answer is routed back to the right client.
4. **ICE candidate rewriting (optional):** each server can define a `publicIp` used to replace the IP in ICE candidates returned by that backend.

Discovery packets are encrypted (AES-ECB, key = SHA-256 of `0xdeadbeef`) and carry an HMAC-SHA256 checksum. The relay implements this codec itself; the `ServerData` payload is never modified.

## Build

Prerequisites: Go 1.27 or newer.

```bash
git clone https://github.com/jsandas/minecraft-bedrock-broadcast-relay.git
cd minecraft-bedrock-broadcast-relay
make build            # builds ./minecraft-bedrock-broadcast-relay
# or directly:
go build -o minecraft-bedrock-broadcast-relay ./cmd/minecraft-bedrock-broadcast-relay
```

## Usage

### Configuration file

Use `-config` (or `NN_CONFIG_FILE`) to advertise multiple servers from one relay:

```yaml
# relay.yaml
listenAddr: "0.0.0.0:7551"
pingInterval: 5s
ttl: 15s

servers:
  - name: survival
    remoteAddr: "10.4.10.113:7551"
    publicIp: "10.4.10.113"
  - name: creative
    remoteAddr: "10.4.10.114:7551"
    publicIp: "10.4.10.114"
```

```bash
./minecraft-bedrock-broadcast-relay -config relay.yaml
```

`name` and `remoteAddr` are required for every server. Names and exact remote addresses must be unique. `publicIp` is optional. Explicit `-listen`, `-ping-interval`, and `-ttl` flags override their file values. `NN_LISTEN_ADDR` also overrides `listenAddr`.

File mode cannot be combined with the legacy `-remote`/`NN_REMOTE_ADDR` or `-public-ip`/`NN_PUBLIC_IP` options because the server-specific values belong under `servers`. The configuration is read at startup; restart the relay after changing it.

### Single-server compatibility

Existing single-server invocations remain supported when `-config` is not used:

```bash
./minecraft-bedrock-broadcast-relay -remote 10.4.10.113:7551
```

| Flag | Env Variable | Default | Description |
| :--- | :--- | :--- | :--- |
| `-config` | `NN_CONFIG_FILE` | *(empty)* | YAML configuration file for one or more servers |
| `-remote` | `NN_REMOTE_ADDR` | `10.4.10.222:7551` | Backend discovery address (server or load balancer `IP:7551`) |
| `-listen` | `NN_LISTEN_ADDR` | `0.0.0.0:7551` | Local UDP address that receives LAN broadcasts |
| `-ping-interval` | — | `5s` | How often the backend is queried |
| `-ttl` | — | `15s` | Stop answering discovery if the backend has been silent this long |
| `-public-ip` | `NN_PUBLIC_IP` | *(empty)* | Rewrite ICE candidate IPs from the backend to this address |

## Ports

| Port | Where | Purpose |
| :--- | :--- | :--- |
| UDP `7551` | Relay host (inbound from the LAN) | Discovery and signaling from clients |
| UDP `7551` | Server or load balancer | Discovery and signaling toward the backend |
| UDP game port (default `19132`) | Server or load balancer | WebRTC game traffic from clients. Set with `server-udp-ports` in `server.properties`. |

The server must publish the game port **with the same number on the host (or load balancer) and in the container**, because only the IP of ICE candidates is rewritten, never the port. A single port is enough. For example `server-udp-ports=19132:19132` served two clients at the same time in testing.

## When do you need `publicIp` / `-public-ip`?

The server advertises its own address as an ICE candidate, which is usually a container or pod address the client cannot reach. A connection still succeeds when the **server can open the connection to the client** (the server is the active ICE side), which is the normal case on a flat network.

| Situation | `publicIp` |
| :--- | :--- |
| Server can reach the client's LAN address (flat network, permissive egress) | Not needed |
| Server cannot initiate to the client (firewall, no route back to the client's subnet, different network) | **Required**: set it to the address where the server is reachable, for example the **load balancer IP** |

`publicIp` must be the address of the **server side**, never the relay's own host (unless the server runs on the same machine). In multi-server mode it is configured independently for each server.

This was verified by blocking container-originated UDP to the client with an iptables rule in `DOCKER-USER` (`-m conntrack --ctstate NEW -j DROP`): without `-public-ip` the join failed, with `-public-ip <server IP>` it worked.

## Running with Docker

The relay must receive LAN broadcasts, so it needs host networking on a machine on the clients' LAN. The sample configuration advertises multiple servers while binding UDP `7551` only once:

```bash
docker build -t minecraft-bedrock-broadcast-relay .
docker run -d --name minecraft-bedrock-broadcast-relay --restart unless-stopped --net=host \
  -v "$PWD/relay.example.yaml:/config/relay.yaml:ro" \
  minecraft-bedrock-broadcast-relay -config /config/relay.yaml
```

[`docker-compose.yaml`](docker-compose.yaml) mounts [`relay.example.yaml`](relay.example.yaml) and uses host networking.

Multiple backends are handled by one relay process, but host networking is still required for this relay to receive LAN broadcasts. Normal container bridge/NAT publishing generally forwards unicast packets, not LAN broadcasts. Per-server configuration avoids running multiple relay containers that would otherwise compete for host UDP port `7551`.

## Helm

Set `relayConfig.servers` to generate and mount a ConfigMap:

```yaml
relayConfig:
  listenAddr: "0.0.0.0:7551"
  pingInterval: 5s
  ttl: 15s
  servers:
    - name: survival
      remoteAddr: "minecraft-survival:7551"
      publicIp: "10.4.10.113"
    - name: creative
      remoteAddr: "minecraft-creative:7551"
      publicIp: "10.4.10.114"
```

The chart continues to use host networking. It retains the legacy `remoteAddr`, `listenAddr`, and `publicIp` values for single-server deployments when `servers` is empty.

If a Bedrock server itself is containerized, publish the ports the relay and clients need (`19132/udp` for WebRTC and `7551/udp` for discovery). Do not map another container to host UDP `7551` on the relay host; use a different host port or run that server on another host.

## Current limitations

* Tested against a Bedrock dedicated server (1.26.x) in Docker on a separate VM with two simultaneous clients. Not yet tested against a Kubernetes load balancer, where NAT and source-IP handling may differ.
* Each discovery response is cached for up to `pingInterval` / `-ping-interval`, so a server that rotates its nonce may briefly advertise a stale one.
* If multiple servers advertise the same NetherNet network ID at the same time, signaling addressed to that ID is dropped as ambiguous rather than being sent to the wrong server.
* ICE candidate rewriting changes the IP only. The game port must match end to end.
* The NetherNet protocol is reverse engineered and may change. See [df-mc/nethernet-spec](https://github.com/df-mc/nethernet-spec) and [df-mc/go-nethernet](https://github.com/df-mc/go-nethernet).

---

## Development

```bash
make test-unit     # go test -v ./...
make quality       # gofmt check, go mod tidy check, golangci-lint
make help          # all targets
```
