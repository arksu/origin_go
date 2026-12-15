package network

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	"origin/internal/config"
	netproto "origin/internal/network/proto"
	"origin/internal/types"
)

type Server struct {
	cfg        *config.NetworkConfig
	gameCfg    *config.GameConfig
	listener   net.Listener
	httpServer *http.Server
	logger     *zap.Logger

	clients   map[uint64]*Client
	clientsMu sync.RWMutex
	nextID    atomic.Uint64

	onConnect    func(*Client)
	onDisconnect func(*Client)
	onMessage    func(*Client, []byte)

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type Client struct {
	ID                     uint64
	conn                   net.Conn
	server                 *Server
	logger                 *zap.Logger
	sendCh                 chan []byte
	audioCh                chan []byte
	closeCh                chan struct{}
	closeOnce              sync.Once
	authenticationMu       sync.Mutex
	authenticationInFlight bool
	disconnectPending      bool
	writeBuf               *bufio.Writer
	CharacterID            types.EntityID
	layer                  atomic.Int64
	StreamEpoch            atomic.Uint32
	InWorld                atomic.Bool
	criticalSendFailed     atomic.Bool

	DeadObserverDeadlineUnixMs atomic.Int64
}

// Layer can change on a transfer worker while the connection receives input.
// Read it once when choosing a command inbox and stamping the command.
func (c *Client) Layer() int { return int(c.layer.Load()) }

func (c *Client) SetLayer(layer int) { c.layer.Store(int64(layer)) }

// SendError sends an error message to the client
func (c *Client) SendError(errorCode netproto.ErrorCode, errorMsg string) {
	response := &netproto.ServerMessage{
		Payload: &netproto.ServerMessage_Error{
			Error: &netproto.S2C_Error{
				Code:    errorCode,
				Message: errorMsg,
			},
		},
	}

	data, err := proto.Marshal(response)
	if err != nil {
		c.logger.Error("Failed to marshal error", zap.Uint64("client_id", c.ID), zap.Error(err))
		return
	}

	c.Send(data)
}

// SendWarning sends a warning message to the client
func (c *Client) SendWarning(warningCode netproto.WarningCode, message string) {
	response := &netproto.ServerMessage{
		Payload: &netproto.ServerMessage_Warning{
			Warning: &netproto.S2C_Warning{
				Code:    warningCode,
				Message: message,
			},
		},
	}

	data, err := proto.Marshal(response)
	if err != nil {
		c.logger.Error("Failed to marshal warning", zap.Uint64("client_id", c.ID), zap.Error(err))
		return
	}

	c.Send(data)
}

func NewServer(cfg *config.NetworkConfig, gameCfg *config.GameConfig, logger *zap.Logger) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		cfg:     cfg,
		gameCfg: gameCfg,
		logger:  logger,
		clients: make(map[uint64]*Client),
		ctx:     ctx,
		cancel:  cancel,
	}
}

func (s *Server) SetOnConnect(fn func(*Client)) {
	s.onConnect = fn
}

func (s *Server) SetOnDisconnect(fn func(*Client)) {
	s.onDisconnect = fn
}

func (s *Server) SetOnMessage(fn func(*Client, []byte)) {
	s.onMessage = fn
}

func (s *Server) Start(addr string, mux *http.ServeMux) error {
	if mux == nil {
		mux = http.NewServeMux()
	}
	mux.HandleFunc("/ws", s.handleWebSocket)
	mux.HandleFunc("/freemem", s.handleFreeMem)

	s.httpServer = &http.Server{
		Addr:    addr,
		Handler: mux,
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.listener = ln

	s.logger.Info("WebSocket server listening", zap.String("addr", addr))

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := s.httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error("HTTP server error", zap.Error(err))
		}
	}()

	return nil
}

func (s *Server) Stop() {
	s.logger.Info("Stopping network server")
	s.cancel()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if s.httpServer != nil {
		s.logger.Info("Stopping httpServer")
		s.httpServer.Shutdown(ctx)
	}

	s.logger.Info("Close clients")
	s.clientsMu.Lock()
	clients := make([]*Client, 0, len(s.clients))
	for _, c := range s.clients {
		clients = append(clients, c)
	}
	s.clientsMu.Unlock()

	for _, c := range clients {
		c.Close()
	}

	s.wg.Wait()
	s.logger.Info("WebSocket server stopped")
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, _, _, err := ws.UpgradeHTTP(r, w)
	if err != nil {
		s.logger.Error("WebSocket upgrade failed", zap.Error(err))
		return
	}

	clientID := s.nextID.Add(1)
	client := &Client{
		ID:       clientID,
		conn:     conn,
		server:   s,
		logger:   s.logger.Named("client").With(zap.Uint64("id", clientID)),
		sendCh:   make(chan []byte, s.gameCfg.SendChannelBuffer),
		audioCh:  make(chan []byte, s.gameCfg.Audio.QueueCapacity),
		closeCh:  make(chan struct{}),
		writeBuf: bufio.NewWriterSize(conn, 4096),
	}

	s.clientsMu.Lock()
	// HTTP shutdown does not wait for upgraded sockets. Register both loops
	// before Stop can snapshot this client, including while onConnect runs.
	if s.ctx.Err() != nil {
		s.clientsMu.Unlock()
		conn.Close()
		return
	}
	s.wg.Add(2)
	s.clients[client.ID] = client
	s.clientsMu.Unlock()

	if s.onConnect != nil {
		s.onConnect(client)
	}

	go client.readLoop()
	go client.writeLoop()
}

func (s *Server) handleFreeMem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.logger.Info("Freeing memory")

	// Force garbage collection
	runtime.GC()

	// Force return memory to OS
	debug.FreeOSMemory()

	// Get memory stats after cleanup
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	w.Header().Set("Content-Type", "application/json")
	response := map[string]interface{}{
		"status": "ok",
		"memory": map[string]interface{}{
			"alloc_mb":       m.Alloc / 1024 / 1024,
			"total_alloc_mb": m.TotalAlloc / 1024 / 1024,
			"sys_mb":         m.Sys / 1024 / 1024,
			"num_gc":         m.NumGC,
		},
	}

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(response)
}

func (c *Client) readLoop() {
	defer c.server.wg.Done()
	defer c.Close()

	for {
		err := c.conn.SetReadDeadline(time.Now().Add(c.server.cfg.ReadTimeout))
		if err != nil {
			c.logger.Error("Failed to set read deadline", zap.Uint64("client_id", c.ID), zap.Error(err))
			return
		}

		msg, op, err := wsutil.ReadClientData(c.conn)
		if err != nil {
			return
		}

		if op == ws.OpBinary && c.server.onMessage != nil {
			c.server.onMessage(c, msg)
		}

		select {
		case <-c.closeCh:
			return
		case <-c.server.ctx.Done():
			return
		default:
		}
	}
}

func (c *Client) writeLoop() {
	defer c.server.wg.Done()
	defer c.Close()

	for {
		// Audio never occupies gameplay slots, even when both queues are ready.
		select {
		case <-c.closeCh:
			return
		case <-c.server.ctx.Done():
			return
		case msg := <-c.sendCh:
			if err := c.writePendingMessages(msg, nil); err != nil {
				return
			}
		case audio := <-c.audioCh:
			if err := c.writePendingMessages(nil, audio); err != nil {
				return
			}
		}
	}
}

func (c *Client) writePendingMessages(firstGameplay, pendingAudio []byte) error {
	if c.shutdownRequested() {
		return context.Canceled
	}
	if err := c.conn.SetWriteDeadline(time.Now().Add(c.server.cfg.WriteTimeout)); err != nil {
		return err
	}
	if firstGameplay != nil {
		if err := wsutil.WriteServerBinary(c.writeBuf, firstGameplay); err != nil {
			return err
		}
	}
	for {
		if c.shutdownRequested() {
			return context.Canceled
		}
		select {
		case message := <-c.sendCh:
			if err := wsutil.WriteServerBinary(c.writeBuf, message); err != nil {
				return err
			}
			continue
		default:
		}
		if pendingAudio == nil {
			select {
			case pendingAudio = <-c.audioCh:
				// Gameplay may arrive between selecting audio and writing it.
				continue
			default:
				return c.writeBuf.Flush()
			}
		}
		if c.InWorld.Load() {
			if err := wsutil.WriteServerBinary(c.writeBuf, pendingAudio); err != nil {
				return err
			}
		}
		// Send at most one audio batch between gameplay drains.
		return c.writeBuf.Flush()
	}
}

func (c *Client) shutdownRequested() bool {
	select {
	case <-c.closeCh:
		return true
	default:
	}
	return c.server != nil && c.server.ctx != nil && c.server.ctx.Err() != nil
}

type AudioSendResult uint8

const (
	AudioSendAccepted AudioSendResult = iota
	AudioSendFull
	AudioSendClosed
)

// SendAudio takes ownership of payload on acceptance; callers must not reuse it.
func (c *Client) SendAudio(payload []byte) AudioSendResult {
	if c == nil || !c.InWorld.Load() || c.criticalSendFailed.Load() || c.shutdownRequested() {
		return AudioSendClosed
	}
	select {
	case c.audioCh <- payload:
		return AudioSendAccepted
	default:
		return AudioSendFull
	}
}

func (c *Client) Send(data []byte) {
	select {
	case c.sendCh <- data:
	default:
		c.server.logger.Warn("Client send buffer full, dropping message", zap.Uint64("client_id", c.ID))
	}
}

// Losing a visibility transition leaves the client permanently out of sync.
func (c *Client) SendChunkVisibility(data []byte) bool {
	return c.SendCritical(data)
}

// SendCritical never silently drops a state transition on a live connection.
func (c *Client) SendCritical(data []byte) bool {
	if c.criticalSendFailed.Load() {
		return false
	}
	select {
	case <-c.closeCh:
		return false
	case c.sendCh <- data:
		return true
	default:
		if c.criticalSendFailed.CompareAndSwap(false, true) {
			c.server.logger.Warn("Critical send buffer full, closing connection", zap.Uint64("client_id", c.ID))
			// Dispatchers hold ClientsMu; disconnect callbacks may need its write lock.
			go c.Close()
		}
		return false
	}
}

func (c *Client) Close() {
	c.closeOnce.Do(func() {
		close(c.closeCh)
		c.conn.Close()

		c.server.clientsMu.Lock()
		delete(c.server.clients, c.ID)
		c.server.clientsMu.Unlock()

		c.authenticationMu.Lock()
		if c.authenticationInFlight {
			// Authentication may still commit its online flag. Its completion
			// publishes the association before notifying disconnect exactly once.
			c.disconnectPending = true
			c.authenticationMu.Unlock()
			return
		}
		c.authenticationMu.Unlock()
		if c.server.onDisconnect != nil {
			c.server.onDisconnect(c)
		}
	})
}

// BeginAuthentication serializes the initial identity association with the
// disconnect notification, without holding a mutex during database work.
func (c *Client) BeginAuthentication() bool {
	c.authenticationMu.Lock()
	defer c.authenticationMu.Unlock()
	select {
	case <-c.closeCh:
		return false
	default:
	}
	if c.authenticationInFlight || c.CharacterID != 0 {
		return false
	}
	c.authenticationInFlight = true
	return true
}

// EndAuthentication must follow every successful BeginAuthentication, including
// database errors. If Close arrived meanwhile, the existing disconnect handler
// now observes the final association and performs its normal guarded cleanup.
func (c *Client) EndAuthentication() {
	c.authenticationMu.Lock()
	c.authenticationInFlight = false
	notify := c.disconnectPending
	c.disconnectPending = false
	c.authenticationMu.Unlock()
	if notify && c.server.onDisconnect != nil {
		c.server.onDisconnect(c)
	}
}

func (c *Client) Done() <-chan struct{} {
	return c.closeCh
}

func (c *Client) SetDeadObserverDeadlineUnixMs(deadlineUnixMs int64) {
	c.DeadObserverDeadlineUnixMs.Store(deadlineUnixMs)
}

func (c *Client) ClearDeadObserverMode() {
	c.DeadObserverDeadlineUnixMs.Store(0)
}

func (c *Client) IsDeadObserverMode() bool {
	return c.DeadObserverDeadlineUnixMs.Load() > 0
}

func (s *Server) GetClient(id uint64) *Client {
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	return s.clients[id]
}

func (s *Server) ClientCount() int {
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	return len(s.clients)
}

func (s *Server) BroadcastToAllClients(data []byte) {
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	for _, c := range s.clients {
		c.Send(data)
	}
}
