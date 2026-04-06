package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/bluenviron/gortsplib/v4"
	"github.com/bluenviron/gortsplib/v4/pkg/base"
	"github.com/bluenviron/gortsplib/v4/pkg/description"
	"github.com/bluenviron/gortsplib/v4/pkg/format"
	"github.com/pion/rtp"
)

// =============================================================================
// Config
// =============================================================================

var (
	sourceURL    = flag.String("source", "rtsp://127.0.0.1:4440/hofplatz/mainStream", "Source RTSP URL")
	listenAddr   = flag.String("listen", ":4441", "RTSP listen address")
	streamPath   = flag.String("path", "stream", "RTSP stream path")
	httpAddr     = flag.String("http", ":4442", "HTTP status address")
	reconnectMin = flag.Duration("reconnect-min", 2*time.Second, "Min reconnect delay")
	reconnectMax = flag.Duration("reconnect-max", 30*time.Second, "Max reconnect delay")
)

// =============================================================================
// Global State
// =============================================================================

var (
	// Server
	server *gortsplib.Server

	// Stream (shared by all clients) — streamMu also protects lastConnect
	streamMu    sync.RWMutex
	stream      *gortsplib.ServerStream
	desc        *description.Session
	lastConnect time.Time

	// Stats
	connected       atomic.Bool
	clientCount     atomic.Int64
	restartCount    atomic.Int64
	packetsReceived atomic.Uint64
)

// =============================================================================
// RTSP Server Handler
// =============================================================================

type Handler struct{}

func (h *Handler) OnConnOpen(ctx *gortsplib.ServerHandlerOnConnOpenCtx) {
	log.Printf("📺 Client verbunden: %s", ctx.Conn.NetConn().RemoteAddr())
}

func (h *Handler) OnConnClose(ctx *gortsplib.ServerHandlerOnConnCloseCtx) {
	log.Printf("📺 Client getrennt: %s (error: %v)", ctx.Conn.NetConn().RemoteAddr(), ctx.Error)
}

func (h *Handler) OnSessionOpen(ctx *gortsplib.ServerHandlerOnSessionOpenCtx) {
	clientCount.Add(1)
	log.Printf("📺 Session geöffnet (clients: %d)", clientCount.Load())
}

func (h *Handler) OnSessionClose(ctx *gortsplib.ServerHandlerOnSessionCloseCtx) {
	clientCount.Add(-1)
	log.Printf("📺 Session geschlossen (clients: %d)", clientCount.Load())
}

func isValidPath(reqPath string) bool {
	expected := "/" + *streamPath
	return strings.TrimRight(reqPath, "/") == expected
}

func (h *Handler) OnDescribe(ctx *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	if !isValidPath(ctx.Path) {
		log.Printf("⚠️ DESCRIBE für unbekannten Pfad: %s", ctx.Path)
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}

	streamMu.RLock()
	defer streamMu.RUnlock()

	if stream == nil || desc == nil {
		log.Printf("⚠️ DESCRIBE aber kein Stream verfügbar")
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}

	return &base.Response{StatusCode: base.StatusOK}, stream, nil
}

func (h *Handler) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	if !isValidPath(ctx.Path) {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}

	streamMu.RLock()
	defer streamMu.RUnlock()

	if stream == nil {
		return &base.Response{StatusCode: base.StatusNotFound}, nil, nil
	}

	return &base.Response{StatusCode: base.StatusOK}, stream, nil
}

func (h *Handler) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	return &base.Response{StatusCode: base.StatusOK}, nil
}

// =============================================================================
// Source Connection
// =============================================================================

func connectToSource() error {
	log.Printf("🔌 Verbinde zu: %s", *sourceURL)

	u, err := base.ParseURL(*sourceURL)
	if err != nil {
		return fmt.Errorf("URL parse: %w", err)
	}

	// TCP Transport für Stabilität
	transport := gortsplib.TransportTCP

	client := &gortsplib.Client{
		Transport:    &transport,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
	}

	err = client.Start(u.Scheme, u.Host)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}

	// Get media description
	sourceDesc, _, err := client.Describe(u)
	if err != nil {
		client.Close()
		return fmt.Errorf("describe: %w", err)
	}

	// Log codecs
	for i, m := range sourceDesc.Medias {
		for _, f := range m.Formats {
			log.Printf("  📹 Media %d: %s", i, f.Codec())
		}
	}

	// Setup all medias
	err = client.SetupAll(sourceDesc.BaseURL, sourceDesc.Medias)
	if err != nil {
		client.Close()
		return fmt.Errorf("setup: %w", err)
	}

	// Create server stream
	streamMu.Lock()
	desc = sourceDesc
	stream = gortsplib.NewServerStream(server, sourceDesc)
	streamMu.Unlock()

	// Track last packet time for watchdog
	var lastPacket atomic.Int64
	lastPacket.Store(time.Now().UnixNano())

	// RTP packet callback - forward to server stream
	client.OnPacketRTPAny(func(m *description.Media, f format.Format, pkt *rtp.Packet) {
		packetsReceived.Add(1)
		lastPacket.Store(time.Now().UnixNano())

		streamMu.RLock()
		s := stream
		streamMu.RUnlock()

		if s != nil {
			s.WritePacketRTP(m, pkt)
		}
	})

	// Start playing
	_, err = client.Play(nil)
	if err != nil {
		streamMu.Lock()
		stream = nil
		desc = nil
		streamMu.Unlock()
		client.Close()
		return fmt.Errorf("play: %w", err)
	}

	connected.Store(true)
	streamMu.Lock()
	lastConnect = time.Now()
	streamMu.Unlock()
	log.Printf("✅ Verbunden! Medias: %d", len(sourceDesc.Medias))

	// Watchdog: kill connection if no packets for 15s
	watchdogDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-watchdogDone:
				return
			case <-ticker.C:
				last := time.Unix(0, lastPacket.Load())
				if time.Since(last) > 15*time.Second {
					log.Printf("⚠️ Watchdog: keine Pakete seit %v, trenne Verbindung", time.Since(last).Round(time.Second))
					client.Close()
					return
				}
			}
		}
	}()

	// Wait for disconnect
	err = client.Wait()
	close(watchdogDone)

	// Cleanup
	connected.Store(false)
	streamMu.Lock()
	if stream != nil {
		stream.Close()
		stream = nil
	}
	desc = nil
	streamMu.Unlock()

	return err
}

func sourceLoop() {
	backoff := *reconnectMin

	for {
		startTime := time.Now()

		err := connectToSource()
		if err != nil {
			log.Printf("❌ Fehler: %v", err)
		} else {
			log.Printf("⚠️ Verbindung getrennt")
		}

		// Reset backoff if connected >5min
		if time.Since(startTime) > 5*time.Minute {
			backoff = *reconnectMin
			log.Println("✅ War >5min stabil, reset backoff")
		}

		restartCount.Add(1)
		log.Printf("⏳ Reconnect in %v (restart #%d)...", backoff, restartCount.Load())
		time.Sleep(backoff)

		// Exponential backoff
		backoff *= 2
		if backoff > *reconnectMax {
			backoff = *reconnectMax
		}
	}
}

// =============================================================================
// HTTP Status Server
// =============================================================================

func startHTTPServer() {
	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if connected.Load() {
			w.WriteHeader(200)
			w.Write([]byte("OK"))
		} else {
			w.WriteHeader(503)
			w.Write([]byte("DISCONNECTED"))
		}
	})

	http.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		streamMu.RLock()
		ready := stream != nil && desc != nil
		streamMu.RUnlock()

		if connected.Load() && ready {
			w.WriteHeader(200)
			w.Write([]byte("READY"))
		} else {
			w.WriteHeader(503)
			w.Write([]byte("NOT READY"))
		}
	})

	http.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		var uptimeSeconds float64
		streamMu.RLock()
		if connected.Load() && !lastConnect.IsZero() {
			uptimeSeconds = time.Since(lastConnect).Seconds()
		}
		streamMu.RUnlock()

		status := struct {
			Connected     bool    `json:"connected"`
			Source        string  `json:"source"`
			Listen        string  `json:"listen"`
			Clients       int64   `json:"clients"`
			Restarts      int64   `json:"restarts"`
			UptimeSeconds float64 `json:"uptime_seconds"`
			Packets       uint64  `json:"packets"`
		}{
			Connected:     connected.Load(),
			Source:        *sourceURL,
			Listen:        fmt.Sprintf("rtsp://localhost%s/%s", *listenAddr, *streamPath),
			Clients:       clientCount.Load(),
			Restarts:      restartCount.Load(),
			UptimeSeconds: uptimeSeconds,
			Packets:       packetsReceived.Load(),
		}

		json.NewEncoder(w).Encode(status)
	})

	go func() {
		log.Printf("📊 HTTP Status: http://localhost%s/status", *httpAddr)
		if err := http.ListenAndServe(*httpAddr, nil); err != nil {
			log.Printf("HTTP Error: %v", err)
		}
	}()
}

// =============================================================================
// Main
// =============================================================================

func main() {
	flag.Parse()

	log.SetFlags(log.Ltime | log.Lmicroseconds)

	fmt.Println("╔═══════════════════════════════════════════╗")
	fmt.Println("║     🎬 Neolink RTSP Proxy v1.0            ║")
	fmt.Println("╚═══════════════════════════════════════════╝")
	log.Printf("Source: %s", *sourceURL)
	log.Printf("Listen: rtsp://localhost%s/%s", *listenAddr, *streamPath)
	log.Printf("Status: http://localhost%s/status", *httpAddr)

	// Start RTSP Server
	handler := &Handler{}
	server = &gortsplib.Server{
		Handler:        handler,
		RTSPAddress:    *listenAddr,
		WriteQueueSize: 2048,
		WriteTimeout:   30 * time.Second,
		ReadTimeout:    30 * time.Second,
	}

	err := server.Start()
	if err != nil {
		log.Fatalf("Server start failed: %v", err)
	}
	defer server.Close()

	log.Printf("🚀 RTSP Server gestartet auf %s", *listenAddr)

	// Start HTTP status server
	startHTTPServer()

	// Start source connection loop
	go sourceLoop()

	// Wait for shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	<-sigChan

	log.Println("🛑 Shutdown...")
}
