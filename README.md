# Neolink RTSP Proxy

RTSP restreaming proxy for Reolink battery cameras running behind [Neolink](https://github.com/quantumentangledandy/neolink). Solves the 100-message buffer overflow that crashes the stream when multiple consumers (Frigate detect + record + live view) connect to Neolink simultaneously.

Comes with a full Docker Compose stack: Neolink, proxy, Frigate NVR, MQTT broker, Telegram notifications, and an integrated watchdog that restarts Neolink when it hangs.

## Do You Need This?

This project is specifically for **older Reolink battery cameras that lack native RTSP**. Most Reolink cameras (all wired/PoE models, all newer battery models) already support RTSP out of the box and don't need Neolink or this proxy at all.

**You need this if** you have one of these cameras and want to use it with Frigate or another NVR:
- Reolink Argus Eco
- Reolink Argus 2
- Reolink Argus Pro
- Reolink Argus PT (original)
- Reolink E1 (original)
- Reolink Lumus

**You don't need this if** you have:
- Any Reolink PoE/wired camera (RLC-510A, RLC-810A, RLC-823A, etc.) -- these have RTSP at `rtsp://<ip>:554/h264Preview_01_main`
- Newer battery cameras (Argus 3 Pro, Argus 4 Pro, Argus PT Ultra, Argus Track) -- these added RTSP in firmware
- Any camera that already works directly with [go2rtc](https://github.com/AlexxIT/go2rtc) or Frigate's built-in restream

**Alternative approach:** [go2rtc](https://github.com/AlexxIT/go2rtc) (built into Frigate since v0.12) can connect to some Reolink cameras via their HTTP API without Neolink. Worth trying first -- if it works for your model, you don't need any of this. This proxy exists because go2rtc doesn't speak the Baichuan protocol that the older battery cameras require.

## The Problem

Reolink Argus Eco (and similar battery cameras) use a proprietary "Baichuan" protocol instead of standard RTSP. Neolink bridges Baichuan to RTSP, but it has a hardcoded 100-message internal buffer (`mpsc(100)` in `factory.rs`). When multiple clients connect -- e.g. Frigate pulling both a detect and a record stream plus a browser live view -- the buffer overflows and Neolink silently drops frames or crashes.

This proxy sits between Neolink and your consumers. It connects to Neolink as a **single client**, then restreams the RTP packets to unlimited downstream clients with zero transcoding overhead.

```
Camera (Baichuan)
    |
Neolink (:4440)        <-- single RTSP connection
    |
RTSP Proxy (:4441)     <-- unlimited clients
    |
    +-- Frigate detect
    +-- Frigate record
    +-- Browser live view
    +-- Mobile app
```

## What's in the Stack

| Container | Purpose |
|-----------|---------|
| **neolink** | Baichuan-to-RTSP bridge for Reolink cameras |
| **neolink-proxy** | This project. Single-consumer RTSP restreamer (Go, ~400 lines) |
| **frigate** | NVR with object detection, recording, LPR, face recognition |
| **mosquitto** | MQTT broker for push-based event delivery |
| **bello** (frigate-notify) | Sends Telegram notifications on detection events |
| **watchdog** | Monitors proxy packet flow, restarts Neolink when it hangs |

## Quick Start

### 1. Clone and configure

```bash
git clone https://github.com/Rene-Roscher/neolink-stack.git
cd neolink-stack

# Camera config -- set your password and camera UID
cp config/neolink.example.toml config/neolink.toml
nano config/neolink.toml

# Frigate config -- adjust camera name, zones, objects
cp config/frigate.example.yml config/frigate.yml

# Telegram notifications (optional)
cp config/frigate-notify.example.yml config/frigate-notify.yml
nano config/frigate-notify.yml  # set bot token + chat ID
```

### 2. Build the YOLOv9 detection model

The proxy ships without a detection model. Build the lightweight YOLOv9-t (8 MB, 320x320) for Frigate:

```bash
mkdir -p data/frigate-config
cd data/frigate-config
docker build . --build-arg MODEL_SIZE=t --build-arg IMG_SIZE=320 --output . -f- <<'EOF'
FROM python:3.11 AS build
RUN apt-get update && apt-get install --no-install-recommends -y cmake libgl1 && rm -rf /var/lib/apt/lists/*
COPY --from=ghcr.io/astral-sh/uv:0.10.4 /uv /bin/
WORKDIR /yolov9
ADD https://github.com/WongKinYiu/yolov9.git .
RUN uv pip install --system -r requirements.txt
RUN uv pip install --system onnx==1.18.0 onnxruntime onnx-simplifier==0.4.* onnxscript
ARG MODEL_SIZE
ARG IMG_SIZE
ADD https://github.com/WongKinYiu/yolov9/releases/download/v0.1/yolov9-${MODEL_SIZE}-converted.pt yolov9-${MODEL_SIZE}.pt
RUN sed -i "s/ckpt = torch.load(attempt_download(w), map_location='cpu')/ckpt = torch.load(attempt_download(w), map_location='cpu', weights_only=False)/g" models/experimental.py
RUN python3 export.py --weights ./yolov9-${MODEL_SIZE}.pt --imgsz ${IMG_SIZE} --simplify --include onnx
FROM scratch
ARG MODEL_SIZE
ARG IMG_SIZE
COPY --from=build /yolov9/yolov9-${MODEL_SIZE}.onnx /yolov9-${MODEL_SIZE}-${IMG_SIZE}.onnx
EOF
cd ../..
```

### 3. Start everything

```bash
docker compose up --build -d
```

### 4. Check it works

```bash
# Proxy connected?
curl http://localhost:4442/status

# Frigate running?
open http://localhost:5000

# Test the RTSP stream
ffplay -rtsp_transport tcp rtsp://127.0.0.1:4441/stream
```

## Configuration

### Neolink (`config/neolink.toml`)

```toml
bind = "0.0.0.0"
bind_port = 4440

[[cameras]]
name = "hofplatz"
username = "admin"
password = "YOUR_PASSWORD"
uid = "YOUR_CAMERA_UID"          # find via Reolink app or neolink discovery
stream = "mainStream"
push_notifications = false       # prevents log spam
```

Find your camera UID in the Reolink app under Device Info, or look at Neolink's discovery logs.

### Proxy Flags

The proxy binary accepts these flags (set via `command:` in docker-compose.yml):

| Flag | Default | Description |
|------|---------|-------------|
| `-source` | `rtsp://127.0.0.1:4440/hofplatz/mainStream` | Neolink source URL |
| `-listen` | `:4441` | RTSP server listen address |
| `-path` | `stream` | RTSP stream path |
| `-http` | `:4442` | HTTP status/health server |
| `-reconnect-min` | `2s` | Minimum reconnect delay |
| `-reconnect-max` | `30s` | Maximum reconnect delay (exponential backoff) |

### Frigate (`config/frigate.yml`)

See `config/frigate.example.yml` for a complete example. Key sections:

- **Detector**: ONNX with YOLOv9-t. Runs on NVIDIA GPU by default, falls back to CPU.
- **Recording**: H.265 input, H.264 output via NVENC (or libx264 on CPU). Browser-compatible.
- **Objects**: person, car, motorcycle, bicycle, dog, cat -- customizable.
- **Zones**: Define in the Frigate UI under Settings > Masks & Zones. Only events inside alert zones trigger notifications.
- **go2rtc**: H.265-to-H.264 transcoding for browser live view. Runs on-demand, not 24/7.

### Telegram Notifications (`config/frigate-notify.yml`)

See `config/frigate-notify.example.yml`. Requires:
1. Create a Telegram bot via [@BotFather](https://t.me/BotFather)
2. Get your chat ID via [@userinfobot](https://t.me/userinfobot)
3. Send your bot a message first (otherwise Telegram blocks delivery)

Notifications use MQTT (push, 1-2s latency). Only events inside configured zones are sent.

## GPU Support

The stack supports NVIDIA GPUs for hardware decode/encode and detection. On systems without a GPU, everything falls back to CPU automatically.

**With NVIDIA GPU:**
- H.265 decode via NVDEC
- H.264 recording encode via NVENC
- YOLOv9 detection via ONNX + CUDA (~6ms per frame)

**Without GPU:**
- CPU H.265 decode via ffmpeg
- CPU H.264 encode via libx264 ultrafast
- YOLOv9 detection via ONNX CPU (~33ms per frame)

To switch to CPU-only, edit `config/frigate.yml`:
```yaml
detectors:
  onnx:
    type: onnx
    device: CPU
```
And remove the `ffmpeg: hwaccel_args:` line, switch `h264_nvenc` to `libx264 -preset ultrafast -crf 23` in `output_args`.

## Watchdog

Neolink has a known bug where its GStreamer pipeline gets stuck in a dead state ("App source is closed") without recovering. The watchdog container monitors the proxy's packet counter every 30 seconds. If no new packets arrive for 2 consecutive checks (~60s), it restarts the Neolink container via Docker socket API.

## Proxy Internals

The proxy is a single Go file (`main.go`, ~400 lines) using [gortsplib v4](https://github.com/bluenviron/gortsplib). It:

- Connects to Neolink as a single RTSP/TCP client
- Runs an RTSP server that forwards RTP packets to all connected clients
- Has a built-in watchdog that kills the connection after 15s without packets
- Reconnects with exponential backoff (2s to 30s, resets after 5 min of stability)
- Exposes `/health`, `/ready`, and `/status` HTTP endpoints
- Uses a write queue of 2048 (vs Neolink's 100) with 30s timeouts

## Endpoints

| Endpoint | Description |
|----------|-------------|
| `rtsp://localhost:4441/stream` | RTSP stream (for Frigate, VLC, mobile apps) |
| `http://localhost:4442/status` | JSON status (connected, clients, packets, uptime) |
| `http://localhost:4442/health` | Health check (200 OK / 503 DISCONNECTED) |
| `http://localhost:4442/ready` | Readiness check (stream available) |
| `http://localhost:5000` | Frigate Web UI |

## Security

All services use Docker host networking. By default everything binds to `0.0.0.0` which means anything on your LAN can access the streams.

Recommendations:
- **Enable UFW** and only allow SSH + Tailscale. See the [security section](#securing-the-stack) below.
- **Frigate port 5000** has no authentication. Port **8971** requires login. Block 5000 from LAN.
- **MQTT (1883)** is bound to localhost only by default (via `mosquitto.conf`).
- The camera never talks to the internet. Neolink uses local UDP discovery on the LAN.

### Securing the Stack

```bash
sudo ufw default deny incoming
sudo ufw default allow outgoing
sudo ufw allow 22/tcp                                    # SSH
sudo ufw allow in on tailscale0                          # Tailscale (all traffic)
sudo ufw allow in on docker0                             # Docker internals
sudo ufw allow from 192.168.178.0/24 to any port 8971 proto tcp  # Frigate auth UI from LAN
sudo ufw --force enable
```

After this, the only way to access Frigate/streams from outside the machine is through Tailscale or the authenticated port 8971.

## Remote Access

The whole stack runs locally -- no cloud, no port forwarding, no dynamic DNS. The camera talks to Neolink over the LAN, everything stays on your network. But you probably want to check your cameras while away from home.

The recommended approach is [Tailscale](https://tailscale.com/), a WireGuard-based mesh VPN. It creates a peer-to-peer encrypted tunnel between your devices without exposing any ports to the internet. Free for personal use.

### Setup

1. Install Tailscale on the host machine and your phone
2. Both devices join the same Tailscale network (tailnet)
3. Expose Frigate through Tailscale's built-in reverse proxy:

```bash
tailscale serve --bg --https=443 http://127.0.0.1:5000
```

4. Access Frigate from anywhere: `https://YOUR_TAILSCALE_HOSTNAME/`

For RTSP in mobile camera apps (TinyCam, IP Cam Viewer, VLC): `rtsp://YOUR_TAILSCALE_HOSTNAME:4441/stream` (use TCP transport).

### Why Tailscale and not port forwarding

Opening ports in your router exposes the camera stream to the entire internet. Even with authentication, you're one vulnerability away from a public webcam. Tailscale keeps everything behind a VPN -- your camera feed never touches a public IP. The connection is direct between your devices (P2P), not routed through a third-party server. Only the initial handshake goes through Tailscale's coordination servers, the actual video traffic is point-to-point.

### Without Tailscale

If you don't want Tailscale, you can access everything from the local network. Frigate's authenticated UI is on port 8971 (HTTPS, login required). The unauthenticated port 5000 should be firewalled off from LAN -- see the [security section](#security) above.

## Troubleshooting

**Proxy won't connect to Neolink:**
```bash
docker logs neolink                    # camera found?
docker logs neolink-proxy              # connection errors?
ffplay -rtsp_transport tcp rtsp://127.0.0.1:4440/hofplatz/mainStream  # test directly
```

**Neolink keeps disconnecting (battery camera):**
- Use ethernet, not WiFi. Battery cameras drop UDP sessions over WiFi.
- The watchdog handles automatic recovery, but expect short gaps in recordings.

**Frigate detection not working:**
```bash
curl http://localhost:5000/api/stats   # check detection_fps > 0
docker logs frigate 2>&1 | grep -i error
```

**No Telegram notifications:**
- Did you message the bot first? Telegram requires this.
- Check `docker logs bello-notifier` for zone/label filter drops.
- Events outside configured zones are silently dropped (by design).

**"write queue is full" in proxy logs:**
- Increase `WriteQueueSize` in `main.go` (default 2048). This happens when a client can't consume packets fast enough.

## Building from Source

```bash
go build -o neolink-proxy .
./neolink-proxy -source "rtsp://127.0.0.1:4440/hofplatz/mainStream"
```

Requires Go 1.21+.

## License

MIT
