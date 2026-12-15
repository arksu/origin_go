package game

import (
	"context"
	"errors"
	"fmt"
	"origin/internal/ecs"
	"origin/internal/ecs/systems"
	"origin/internal/network"
	netproto "origin/internal/network/proto"
	"origin/internal/persistence"
	"origin/internal/persistence/repository"
	"origin/internal/timeutil"
	"origin/internal/types"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	"origin/internal/config"
	"origin/internal/game/hearth"
	"origin/internal/game/inventory"
	"origin/internal/game/world"
)

type GameState int32

const (
	GameStateStarting GameState = iota
	GameStateRunning
	GameStateStopping
	GameStateStopped
)

func (gs GameState) String() string {
	switch gs {
	case GameStateStarting:
		return "Starting"
	case GameStateRunning:
		return "Running"
	case GameStateStopping:
		return "Stopping"
	case GameStateStopped:
		return "Stopped"
	default:
		return "Unknown"
	}
}

type tickStats struct {
	durationSum time.Duration
	count       uint64
	minDuration time.Duration
	maxDuration time.Duration
	lastLog     time.Time
	systemStats map[string]ecs.SystemTimingStat // per-system accumulated stats
}

type GameStats struct {
	ConnectedClients int
	TotalPlayers     int
	CurrentTick      uint64
	TickRate         int
	AvgTickDuration  time.Duration
}

type gameDatabase interface {
	WithTx(context.Context, func(*repository.Queries) error) error
	Queries() *repository.Queries
}

type Game struct {
	cfg    *config.Config
	db     gameDatabase
	logger *zap.Logger

	objectFactory       *world.ObjectFactory
	shardManager        *ShardManager
	entityIDManager     *EntityIDManager
	networkServer       *network.Server
	inventoryLoader     *inventory.InventoryLoader
	serverTimeManager   *timeutil.ServerTimeManager
	playerActivity      *playerActivity
	timePersistStopCh   chan struct{}
	timePersistDoneCh   chan struct{}
	timeStateMu         sync.RWMutex
	runtimeSecondsTotal int64
	runtimeRemainder    time.Duration
	runtimeSampledAt    time.Time
	pendingAdminSeconds int64  // Aggregated requests; applied only between shard updates.
	serverConstantsData []byte // Prepared once at initialization; never mutated after publication.

	clock             timeutil.Clock
	startTime         time.Time
	tickRate          int
	tickPeriod        time.Duration
	currentTick       uint64
	state             atomic.Int32 // GameState
	tickStats         tickStats
	enableStats       bool
	enableVisionStats bool
	transferMu        sync.Mutex
	transferInFlight  map[types.EntityID]chan struct{}
	transferService   *PlayerTransferService

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func NewGame(cfg *config.Config, db *persistence.Postgres, objectFactory *world.ObjectFactory, inventoryLoader *inventory.InventoryLoader, inventorySnapshotSender *inventory.SnapshotSender, enableStats bool, enableVisionStats bool, logger *zap.Logger) *Game {
	ctx, cancel := context.WithCancel(context.Background())

	serverTimeManager := timeutil.NewServerTimeManager(db, logger)
	bootstrap, bootstrapErr := serverTimeManager.LoadOrInitBootstrap()
	if bootstrapErr != nil {
		logger.Fatal("Failed to initialize server time bootstrap", zap.Error(bootstrapErr))
	}
	tickPeriod := time.Second / time.Duration(cfg.Game.TickRate)
	clockStart := time.Unix(0, 0)
	clk := timeutil.NewMonotonicClockAt(clockStart)
	if bootstrap.RuntimeSecondsTotal > 0 {
		clk.Advance(time.Duration(bootstrap.RuntimeSecondsTotal) * time.Second)
	}

	g := &Game{
		cfg:                 cfg,
		db:                  db,
		objectFactory:       objectFactory,
		inventoryLoader:     inventoryLoader,
		logger:              logger,
		serverTimeManager:   serverTimeManager,
		clock:               clk,
		startTime:           clk.GameNow(),
		tickRate:            cfg.Game.TickRate,
		tickPeriod:          tickPeriod,
		currentTick:         bootstrap.InitialTick,
		runtimeSecondsTotal: bootstrap.RuntimeSecondsTotal,
		ctx:                 ctx,
		cancel:              cancel,
		enableStats:         enableStats,
		enableVisionStats:   enableVisionStats,
		tickStats: tickStats{
			lastLog:     time.Now(),
			minDuration: time.Hour,
			systemStats: make(map[string]ecs.SystemTimingStat),
		},
		transferInFlight: make(map[types.EntityID]chan struct{}),
	}
	g.state.Store(int32(GameStateStarting))
	var constantsErr error
	g.serverConstantsData, constantsErr = marshalServerConstants(g.tickRate)
	if constantsErr != nil {
		logger.Fatal("Failed to initialize server constants", zap.Error(constantsErr))
	}

	g.entityIDManager = NewEntityIDManager(cfg, db, logger)
	g.shardManager = NewShardManager(cfg, db, g.entityIDManager, objectFactory, inventorySnapshotSender, enableVisionStats, logger)
	g.networkServer = network.NewServer(&cfg.Network, &cfg.Game, logger)
	g.transferService = NewPlayerTransferService(g, logger)
	g.transferService.RegisterParticipant(NewLiftCarryTransferParticipant(logger))

	g.setupNetworkHandlers()
	for _, shard := range g.shardManager.GetShards() {
		shard.SetAdminTeleportExecutor(g)
		shard.SetAdminTimeExecutor(g)
		if handler, ok := shard.actionService.handlers[hearth.ReturnActionID].(*hearthReturnActionHandler); ok {
			handler.game, handler.transfer = g, g.transferService
			handler.index = ecs.GetResource[hearth.Runtime](g.shardManager.GetShard(hearth.SurfaceLayer).world).Index
		}
	}

	g.resetOnlinePlayers()
	hearthIndex := ecs.GetResource[hearth.Runtime](g.shardManager.GetShard(hearth.SurfaceLayer).world).Index
	g.playerActivity = newPlayerActivity(g.db.Queries().UpdateCharacterActivity, hearthIndex.RecordPing, logger)
	g.playerActivity.start()

	return g
}

func (g *Game) setState(state GameState) {
	oldState := g.state.Load()
	g.state.Store(int32(state))
	g.logger.Info("Game state changed", zap.String("old_state", GameState(oldState).String()), zap.String("new_state", state.String()))
}

func (g *Game) getState() GameState {
	return GameState(g.state.Load())
}

func (g *Game) setupNetworkHandlers() {
	g.networkServer.SetOnConnect(func(c *network.Client) {
		if g.getState() == GameStateStopping {
			c.Close()
			return
		}
		g.logger.Info("Client connected", zap.Uint64("client_id", c.ID))
	})

	g.networkServer.SetOnDisconnect(func(c *network.Client) {
		g.handleDisconnect(c)
	})

	g.networkServer.SetOnMessage(func(c *network.Client, data []byte) {
		if g.getState() == GameStateRunning {
			g.handlePacket(c, data)
		}
	})
}

func (g *Game) handlePacket(c *network.Client, data []byte) {
	msg := &netproto.ClientMessage{}
	if err := proto.Unmarshal(data, msg); err != nil {
		g.logger.Warn("Failed to unmarshal packet", zap.Uint64("client_id", c.ID), zap.Error(err))
		return
	}

	if c.IsDeadObserverMode() && !isPayloadAllowedWhileDeadObserver(msg.Payload) {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Character is dead")
		return
	}

	switch payload := msg.Payload.(type) {
	case *netproto.ClientMessage_Ping:
		g.handlePing(c, msg.Sequence, payload.Ping)
	case *netproto.ClientMessage_Auth:
		g.handleAuth(c, msg.Sequence, payload.Auth)
	case *netproto.ClientMessage_PlayerAction:
		g.handlePlayerAction(c, msg.Sequence, payload.PlayerAction)
	case *netproto.ClientMessage_MovementMode:
		g.handleMovementMode(c, msg.Sequence, payload.MovementMode)
	case *netproto.ClientMessage_Chat:
		g.handleChatMessage(c, msg.Sequence, payload.Chat)
	case *netproto.ClientMessage_InventoryOp:
		g.handleInventoryOp(c, msg.Sequence, payload.InventoryOp)
	case *netproto.ClientMessage_OpenContainer:
		g.handleOpenContainer(c, msg.Sequence, payload.OpenContainer)
	case *netproto.ClientMessage_CloseContainer:
		g.handleCloseContainer(c, msg.Sequence, payload.CloseContainer)
	case *netproto.ClientMessage_StartCraftOne:
		g.handleStartCraftOne(c, msg.Sequence, payload.StartCraftOne)
	case *netproto.ClientMessage_StartCraftMany:
		g.handleStartCraftMany(c, msg.Sequence, payload.StartCraftMany)
	case *netproto.ClientMessage_BuildStart:
		g.handleStartBuild(c, msg.Sequence, payload.BuildStart)
	case *netproto.ClientMessage_BuildProgress:
		g.handleBuildProgress(c, msg.Sequence, payload.BuildProgress)
	case *netproto.ClientMessage_BuildTakeBack:
		g.handleBuildTakeBack(c, msg.Sequence, payload.BuildTakeBack)
	case *netproto.ClientMessage_ActivateAction:
		g.handleActivateAction(c, msg.Sequence, payload.ActivateAction)
	case *netproto.ClientMessage_CancelAction:
		g.handleCancelAction(c, msg.Sequence, payload.CancelAction)
	case *netproto.ClientMessage_OpenWindow:
		g.handleOpenWindow(c, msg.Sequence, payload.OpenWindow)
	case *netproto.ClientMessage_CloseWindow:
		g.handleCloseWindow(c, msg.Sequence, payload.CloseWindow)
	default:
		g.logger.Warn("Unknown packet type", zap.Uint64("client_id", c.ID), zap.Any("payload", msg.Payload))
	}
}

func (g *Game) handlePing(c *network.Client, sequence uint32, ping *netproto.C2S_Ping) {
	if ping == nil {
		return
	}
	if g.playerActivity != nil && c.CharacterID != 0 && !c.IsDeadObserverMode() {
		g.playerActivity.recordPing(c.CharacterID, c.ID, g.clock.WallNow())
	}
	serverTimeMs, runtimeSeconds := g.runtimePongSample()
	pong := &netproto.S2C_Pong{
		ClientTimeMs: ping.ClientTimeMs,
		ServerTimeMs: serverTimeMs,
	}
	if c.CharacterID != 0 {
		pong.RuntimeSecondsTotal = &runtimeSeconds
	}

	response := &netproto.ServerMessage{
		Sequence: sequence,
		Payload: &netproto.ServerMessage_Pong{
			Pong: pong,
		},
	}

	data, err := proto.Marshal(response)
	if err != nil {
		g.logger.Error("Failed to marshal pong", zap.Uint64("client_id", c.ID), zap.Error(err))
		return
	}

	c.Send(data)
}

func (g *Game) handlePlayerAction(c *network.Client, sequence uint32, action *netproto.C2S_PlayerAction) {
	if action == nil {
		return
	}
	if c.CharacterID == 0 {
		g.logger.Warn("Player action from unauthenticated client", zap.Uint64("client_id", c.ID))
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}

	// Get the shard for this player
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		g.logger.Error("Shard not found for player action",
			zap.Uint64("client_id", c.ID),
			zap.Int("layer", layer))
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}

	// Determine command type and payload
	var cmdType network.CommandType
	var payload any
	receivedAt := time.Now()

	switch act := action.Action.(type) {
	case *netproto.C2S_PlayerAction_StandUp:
		if act == nil || act.StandUp == nil || !c.InWorld.Load() {
			return
		}
		if !shard.validDirectionalSession(c.CharacterID, c.ID, act.StandUp.StreamEpoch) {
			// Queue only a refusal: the world thread returns the current snapshot
			// without allowing an old connection or epoch to mutate the character.
			if c.StreamEpoch.Load() == act.StandUp.StreamEpoch {
				return
			}
		}
		cmdType = network.CmdStandUp
		payload = act.StandUp
	case *netproto.C2S_PlayerAction_MoveDirection:
		if act == nil || !network.ValidMoveDirection(act.MoveDirection) || !c.InWorld.Load() ||
			c.StreamEpoch.Load() != act.MoveDirection.StreamEpoch || act.MoveDirection.StreamEpoch == 0 {
			return
		}
		cmdType = network.CmdMoveDirection
		payload = act.MoveDirection
		receivedAt = g.clock.WallNow()
	case *netproto.C2S_PlayerAction_MapClick:
		cmdType = network.CmdMapClick
		payload = act.MapClick
	case *netproto.C2S_PlayerAction_SelectContextAction:
		cmdType = network.CmdSelectContextAction
		payload = act.SelectContextAction
	default:
		g.logger.Warn("Unknown player action type",
			zap.Uint64("client_id", c.ID),
			zap.Any("action_type", action.Action))
		return
	}

	// Create command and enqueue
	cmd := &network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence), // Use sequence from ClientMessage as CommandID
		CommandType: cmdType,
		Payload:     payload,
		ReceivedAt:  receivedAt,
		Layer:       layer,
	}

	if err := shard.PlayerInbox().Enqueue(cmd); err != nil {
		var overflowError network.OverflowError
		var rateLimitError network.RateLimitError
		var duplicateCommandError network.DuplicateCommandError
		switch {
		case errors.As(err, &overflowError):
			g.logger.Warn("Command queue overflow",
				zap.Uint64("client_id", c.ID))
			c.SendWarning(netproto.WarningCode_WARN_INPUT_QUEUE_OVERFLOW, "Command queue overflow")
		case errors.As(err, &rateLimitError):
			g.logger.Warn("Rate limit exceeded",
				zap.Uint64("client_id", c.ID))
			c.SendError(netproto.ErrorCode_ERROR_PACKET_PER_SECOND_LIMIT_THRESHOLDED, "Rate limit exceeded")
			c.Close()
		case errors.As(err, &duplicateCommandError):
			// Ignore silently - already processed
		default:
			g.logger.Error("Failed to enqueue command",
				zap.Uint64("client_id", c.ID),
				zap.Error(err))
		}
	}
}

func (g *Game) handleMovementMode(c *network.Client, sequence uint32, movementMode *netproto.C2S_MovementMode) {
	if c.CharacterID == 0 {
		g.logger.Warn("Movement mode update from unauthenticated client", zap.Uint64("client_id", c.ID))
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if movementMode == nil {
		return
	}

	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		g.logger.Error("Shard not found for movement mode update",
			zap.Uint64("client_id", c.ID),
			zap.Int("layer", layer))
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}

	cmd := &network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdSetMovementMode,
		Payload:     movementMode,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	}

	if err := shard.PlayerInbox().Enqueue(cmd); err != nil {
		var overflowError network.OverflowError
		var rateLimitError network.RateLimitError
		var duplicateCommandError network.DuplicateCommandError
		switch {
		case errors.As(err, &overflowError):
			g.logger.Warn("Movement mode queue overflow",
				zap.Uint64("client_id", c.ID))
			c.SendWarning(netproto.WarningCode_WARN_INPUT_QUEUE_OVERFLOW, "Command queue overflow")
		case errors.As(err, &rateLimitError):
			g.logger.Warn("Movement mode rate limit exceeded",
				zap.Uint64("client_id", c.ID))
			c.SendError(netproto.ErrorCode_ERROR_PACKET_PER_SECOND_LIMIT_THRESHOLDED, "Rate limit exceeded")
			c.Close()
		case errors.As(err, &duplicateCommandError):
			// Ignore silently - already processed
		default:
			g.logger.Error("Failed to enqueue movement mode command",
				zap.Uint64("client_id", c.ID),
				zap.Error(err))
		}
	}
}

func (g *Game) handleChatMessage(c *network.Client, sequence uint32, chat *netproto.C2S_ChatMessage) {
	if c.CharacterID == 0 {
		g.logger.Warn("Chat message from unauthenticated client", zap.Uint64("client_id", c.ID))
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}

	// Validate channel (only LOCAL supported for now)
	if chat.Channel != netproto.ChatChannel_CHAT_CHANNEL_LOCAL {
		g.logger.Debug("Unsupported chat channel",
			zap.Uint64("client_id", c.ID),
			zap.String("channel", chat.Channel.String()))
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Only local chat is supported")
		return
	}

	// Validate text
	text := strings.TrimSpace(chat.Text)
	if text == "" {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Empty message")
		return
	}

	if len(text) > g.cfg.Game.ChatMaxLen {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Message too long")
		return
	}

	// Normalize text: strip CR, collapse multiple newlines
	text = strings.ReplaceAll(text, "\r", "")
	text = strings.TrimSpace(text)

	// Get shard
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		g.logger.Error("Shard not found for chat message",
			zap.Uint64("client_id", c.ID),
			zap.Int("layer", layer))
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}

	// Enqueue chat command to player inbox
	cmd := &network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdChat,
		Payload: &network.ChatCommandPayload{
			Channel: netproto.ChatChannel_CHAT_CHANNEL_LOCAL,
			Text:    text,
		},
		ReceivedAt: time.Now(),
		Layer:      layer,
	}

	if err := shard.PlayerInbox().Enqueue(cmd); err != nil {
		switch err.(type) {
		case network.OverflowError:
			c.SendWarning(netproto.WarningCode_WARN_INPUT_QUEUE_OVERFLOW, "Command queue overflow")
		case network.RateLimitError:
			c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Rate limit exceeded")
		default:
			g.logger.Error("Failed to enqueue chat command",
				zap.Uint64("client_id", c.ID),
				zap.Error(err))
			c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Failed to process chat message")
		}
		return
	}

	g.logger.Debug("Chat command enqueued",
		zap.Uint64("client_id", c.ID),
		zap.Int64("character_id", int64(c.CharacterID)),
		zap.Int("text_len", len(text)))
}

func (g *Game) handleInventoryOp(c *network.Client, sequence uint32, inventoryOp *netproto.C2S_InventoryOp) {
	if c.CharacterID == 0 {
		g.logger.Warn("Inventory op from unauthenticated client", zap.Uint64("client_id", c.ID))
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}

	if inventoryOp == nil || inventoryOp.Op == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid inventory operation")
		return
	}

	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		g.logger.Error("Shard not found for inventory op",
			zap.Uint64("client_id", c.ID),
			zap.Int("layer", layer))
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}

	g.logger.Debug("handleInventoryOp", zap.Uint64("client_id", c.ID), zap.Any("inventory_op", inventoryOp))

	cmd := &network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdInventoryOp,
		Payload:     inventoryOp.Op,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	}

	if err := shard.PlayerInbox().Enqueue(cmd); err != nil {
		var overflowError network.OverflowError
		var rateLimitError network.RateLimitError
		var duplicateCommandError network.DuplicateCommandError
		switch {
		case errors.As(err, &overflowError):
			g.logger.Warn("Command queue overflow for inventory op",
				zap.Uint64("client_id", c.ID))
			c.SendWarning(netproto.WarningCode_WARN_INPUT_QUEUE_OVERFLOW, "Command queue overflow")
		case errors.As(err, &rateLimitError):
			g.logger.Warn("Rate limit exceeded for inventory op",
				zap.Uint64("client_id", c.ID))
			c.SendError(netproto.ErrorCode_ERROR_PACKET_PER_SECOND_LIMIT_THRESHOLDED, "Rate limit exceeded")
			c.Close()
		case errors.As(err, &duplicateCommandError):
			// Ignore silently - already processed
		default:
			g.logger.Error("Failed to enqueue inventory op command",
				zap.Uint64("client_id", c.ID),
				zap.Error(err))
		}
	}
}

func (g *Game) handleOpenContainer(c *network.Client, sequence uint32, msg *netproto.C2S_OpenContainer) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil || msg.Ref == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid open container request")
		return
	}

	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}

	cmd := &network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdOpenContainer,
		Payload:     msg.Ref,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	}
	_ = shard.PlayerInbox().Enqueue(cmd)
}

func (g *Game) handleCloseContainer(c *network.Client, sequence uint32, msg *netproto.C2S_CloseContainer) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil || msg.Ref == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid close container request")
		return
	}

	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}

	cmd := &network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdCloseContainer,
		Payload:     msg.Ref,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	}
	_ = shard.PlayerInbox().Enqueue(cmd)
}

func (g *Game) handleStartCraftOne(c *network.Client, sequence uint32, msg *netproto.C2S_StartCraftOne) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil || strings.TrimSpace(msg.CraftKey) == "" {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid craft request")
		return
	}
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}
	cmd := &network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdStartCraftOne,
		Payload:     msg,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	}
	_ = shard.PlayerInbox().Enqueue(cmd)
}

func (g *Game) handleStartCraftMany(c *network.Client, sequence uint32, msg *netproto.C2S_StartCraftMany) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil || strings.TrimSpace(msg.CraftKey) == "" || msg.Cycles == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid craft request")
		return
	}
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}
	cmd := &network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdStartCraftMany,
		Payload:     msg,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	}
	_ = shard.PlayerInbox().Enqueue(cmd)
}

func (g *Game) handleStartBuild(c *network.Client, sequence uint32, msg *netproto.C2S_BuildStart) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil || msg.Pos == nil || strings.TrimSpace(msg.BuildKey) == "" {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid build request")
		return
	}
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}
	_ = shard.PlayerInbox().Enqueue(&network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdStartBuild,
		Payload:     msg,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	})
}

func (g *Game) handleBuildProgress(c *network.Client, sequence uint32, msg *netproto.C2S_BuildProgress) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil || msg.EntityId == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid build progress request")
		return
	}
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}
	_ = shard.PlayerInbox().Enqueue(&network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdBuildProgress,
		Payload:     msg,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	})
}

func (g *Game) handleBuildTakeBack(c *network.Client, sequence uint32, msg *netproto.C2S_BuildTakeBack) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil || msg.EntityId == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid build take-back request")
		return
	}
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}
	_ = shard.PlayerInbox().Enqueue(&network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdBuildTakeBack,
		Payload:     msg,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	})
}

func (g *Game) handleActivateAction(c *network.Client, sequence uint32, msg *netproto.C2S_ActivateAction) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil || strings.TrimSpace(msg.ActionId) == "" {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Action ID is required")
		return
	}
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}
	_ = shard.PlayerInbox().Enqueue(&network.PlayerCommand{
		ClientID: c.ID, CharacterID: c.CharacterID, CommandID: uint64(sequence),
		CommandType: network.CmdActivateAction, Payload: msg, ReceivedAt: time.Now(), Layer: layer,
	})
}

func (g *Game) handleCancelAction(c *network.Client, sequence uint32, msg *netproto.C2S_CancelAction) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid cancel request")
		return
	}
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}
	_ = shard.PlayerInbox().Enqueue(&network.PlayerCommand{
		ClientID: c.ID, CharacterID: c.CharacterID, CommandID: uint64(sequence),
		CommandType: network.CmdCancelAction, Payload: msg, ReceivedAt: time.Now(), Layer: layer,
	})
}

func (g *Game) handleOpenWindow(c *network.Client, sequence uint32, msg *netproto.C2S_OpenWindow) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil || strings.TrimSpace(msg.Name) == "" {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid window name")
		return
	}
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}
	_ = shard.PlayerInbox().Enqueue(&network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdOpenWindow,
		Payload:     msg,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	})
}

func (g *Game) handleCloseWindow(c *network.Client, sequence uint32, msg *netproto.C2S_CloseWindow) {
	if c.CharacterID == 0 {
		c.SendError(netproto.ErrorCode_ERROR_CODE_NOT_AUTHENTICATED, "Not authenticated")
		return
	}
	if msg == nil || strings.TrimSpace(msg.Name) == "" {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Invalid window name")
		return
	}
	layer := c.Layer()
	shard := g.shardManager.GetShard(layer)
	if shard == nil {
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Invalid shard")
		return
	}
	_ = shard.PlayerInbox().Enqueue(&network.PlayerCommand{
		ClientID:    c.ID,
		CharacterID: c.CharacterID,
		CommandID:   uint64(sequence),
		CommandType: network.CmdCloseWindow,
		Payload:     msg,
		ReceivedAt:  time.Now(),
		Layer:       layer,
	})
}

func (g *Game) handleDisconnect(c *network.Client) {
	g.logger.Info("Client disconnected", zap.Uint64("client_id", c.ID))
	if activity := g.playerActivity; activity != nil && activity.endSession(c.CharacterID, c.ID) {
		character := c.CharacterID
		defer func() {
			// Shutdown drains all characters together after network handlers exit.
			if g.getState() == GameStateRunning {
				activity.flushWithTimeout(character)
			}
		}()
	}

	if c.CharacterID != 0 {
		layer := c.Layer()
		if c.IsDeadObserverMode() {
			if shard := g.shardManager.GetShard(layer); shard != nil {
				playerEntityID := c.CharacterID
				shard.PlayerInbox().RemoveClient(c.ID)
				shard.ClientsMu.Lock()
				if activeClient, hasClient := shard.Clients[playerEntityID]; hasClient && activeClient == c {
					delete(shard.Clients, playerEntityID)
				}
				shard.ClientsMu.Unlock()

				shard.mu.Lock()
				playerHandle := shard.world.GetHandleByEntityID(playerEntityID)
				shard.soundEvents.Detach(playerHandle, c.ID)
				cleanupObserverModeStateForHandle(shard.world, playerHandle)
				shard.UnregisterEntityAOI(playerEntityID)
				shard.mu.Unlock()
				g.logger.Debug("Dead observer session ended",
					zap.Uint64("client_id", c.ID),
					zap.Int64("character_id", int64(playerEntityID)),
					zap.Int("layer", layer),
				)
			}
			c.ClearDeadObserverMode()
			c.InWorld.Store(false)
			c.StreamEpoch.Store(0)
			c.CharacterID = 0
			return
		}

		if g.getState() == GameStateRunning {
			disconnectedAt := g.clock.WallNow()
			if shard := g.shardManager.GetShard(layer); shard != nil {
				// Remove client from command queue to clean up rate limiting state
				shard.PlayerInbox().RemoveClient(c.ID)

				if !shard.detachClientForLogout(c, g.clock.GameNow(), time.Duration(g.cfg.Game.DisconnectDelay)*time.Second) {
					return
				}

			}

			g.recordCharacterDisconnect(c.CharacterID, disconnectedAt)
		}
	}

	c.ClearDeadObserverMode()
}

// detachClientForLogout closes only the current session and schedules its body.
// Client binding and detached membership change together under the owner lock.
func (s *Shard) detachClientForLogout(client *network.Client, disconnectedAt time.Time, delay time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	identity := client.CharacterID
	s.ClientsMu.Lock()
	active, exists := s.Clients[identity]
	if exists && active != client {
		s.ClientsMu.Unlock()
		s.logger.Info("Ignoring stale disconnect for character with replacement session",
			zap.Uint64("client_id", client.ID), zap.Uint64("character_id", uint64(identity)))
		return false
	}
	if !exists {
		// A socket that closes during setup has no ownership of an unbound body.
		// The setup/transfer owner queues that body after its restoration finishes.
		client.InWorld.Store(false)
		client.StreamEpoch.Store(0)
		s.ClientsMu.Unlock()
		return true
	}
	delete(s.Clients, identity)
	client.InWorld.Store(false)
	client.StreamEpoch.Store(0)
	s.ClientsMu.Unlock()

	handle := s.world.GetHandleByEntityID(identity)
	if s.soundEvents != nil {
		s.soundEvents.Detach(handle, client.ID)
	}
	if handle == types.InvalidHandle || !s.world.Alive(handle) {
		s.UnregisterEntityAOI(identity)
		return true
	}
	s.queuePlayerLogoutLocked(identity, handle, disconnectedAt, delay)
	return true
}

// queuePlayerLogoutLocked is shared by disconnect and a connection that closes
// before a newly spawned body can attach. It never removes a live body.
func (s *Shard) queuePlayerLogoutLocked(identity types.EntityID, handle types.Handle, disconnectedAt time.Time, delay time.Duration) {
	if detached := ecs.GetResource[ecs.DetachedEntities](s.world); detached.IsDetached(identity) {
		return // Duplicate callbacks retain the original immutable base deadline.
	}
	if s.actionService != nil {
		s.actionService.Cancel(s.world, identity, handle)
	}
	ecs.GetResource[ecs.OpenedWindowsState](s.world).ClearPlayer(identity)
	ecs.ClearPendingAdminClicks(s.world, identity)
	if s.liftService != nil {
		_ = s.liftService.ForceDropCarryAtPlayerPosition(s.world, identity, handle, false)
	}
	if _, _, err := ecs.BreakLinkForPlayer(s.world, identity, ecs.LinkBreakClosed); err != nil {
		s.logger.Warn("Failed to publish LinkBroken on detach", zap.Error(err), zap.Uint64("character_id", uint64(identity)))
	}
	if delay < 0 {
		delay = 0
	}
	expiration := disconnectedAt.Add(delay)
	ecs.GetResource[ecs.DetachedEntities](s.world).AddDetachedEntity(identity, handle, expiration, disconnectedAt)
	ecs.ForgetPlayerStatsState(s.world, identity)
	systems.StopMovementForDetached(s.world, handle)
}

func (g *Game) resetOnlinePlayers() {
	if err := g.db.Queries().ResetOnlinePlayers(g.ctx, g.cfg.Game.Region); err != nil {
		g.logger.Error("Failed to reset online players", zap.Int("region", g.cfg.Game.Region), zap.Error(err))
	} else {
		g.logger.Info("Reset online players", zap.Int("region", g.cfg.Game.Region))
	}
}

func (g *Game) StartGameLoop() {
	initialWallTime := g.initializeRuntimeAccumulator()
	g.setState(GameStateRunning)
	g.startPeriodicServerTimePersist()
	g.wg.Add(1)
	go g.gameLoop(initialWallTime)

	g.logger.Info("Game loop started", zap.Int("tick_rate_hz", g.tickRate))
}

const maxCatchUpTicks = 4
const serverTimePersistInterval = 20 * time.Second

func (g *Game) gameLoop(initialWallTime time.Time) {
	defer g.wg.Done()

	lastWallTime := initialWallTime
	var accum time.Duration
	maxFrameTime := g.tickPeriod * time.Duration(maxCatchUpTicks)

	for {
		if g.getState() != GameStateRunning {
			return
		}

		nowWall := g.clock.WallNow()
		frameTime := nowWall.Sub(lastWallTime)
		lastWallTime = nowWall
		if frameTime < 0 {
			frameTime = 0
		}

		// Runtime time is based on real elapsed wall time, independent from tick catch-up limits.
		g.clock.Advance(frameTime)
		g.accumulateRuntime(nowWall, frameTime)

		frameTimeForTicks := frameTime
		if frameTimeForTicks > maxFrameTime {
			frameTimeForTicks = maxFrameTime
		}
		accum += frameTimeForTicks
		wallUnixMs := nowWall.UnixMilli()

		catchUp := 0
		for accum >= g.tickPeriod && catchUp < maxCatchUpTicks {
			g.timeStateMu.Lock()
			g.currentTick++
			currentTick := g.currentTick
			currentRuntimeSeconds := g.runtimeSecondsTotal
			g.timeStateMu.Unlock()

			// A command in the previous catch-up tick may have advanced runtime.
			runtimeNow := g.clock.GameNow()
			ts := ecs.TimeState{
				Tick:                currentTick,
				TickRate:            g.tickRate,
				TickPeriod:          g.tickPeriod,
				Delta:               g.tickPeriod.Seconds(),
				Now:                 runtimeNow,
				UnixMs:              wallUnixMs,
				WallNow:             nowWall,
				RuntimeSecondsTotal: currentRuntimeSeconds,
				Uptime:              runtimeNow.Sub(g.startTime),
			}

			g.update(ts)
			g.applyPendingAdminTime()

			accum -= g.tickPeriod
			catchUp++
		}

		// Drop excess accumulator to prevent death spiral
		if accum >= g.tickPeriod {
			accum = 0
		}

		// Sleep until next tick
		sleepTime := g.tickPeriod - accum
		select {
		case <-g.ctx.Done():
			return
		case <-time.After(sleepTime):
		}
	}
}

func (g *Game) accumulateStat(name string, d time.Duration) {
	acc := g.tickStats.systemStats[name]
	acc.Name = name
	acc.DurationSum += d
	acc.Count++
	g.tickStats.systemStats[name] = acc
}

func (g *Game) update(ts ecs.TimeState) {
	start := time.Now()

	schedResult := g.shardManager.Update(ts)
	schedDuration := schedResult.TotalDuration

	// Collect per-system stats from all shards (prefixed by shard layer)
	collectStart := time.Now()
	for layer, shard := range g.shardManager.GetShards() {
		for _, st := range shard.World().DrainSystemStats() {
			if st.Count == 0 {
				continue
			}
			name := fmt.Sprintf("S%d:%s", layer, st.Name)
			acc := g.tickStats.systemStats[name]
			acc.Name = name
			acc.DurationSum += st.DurationSum
			acc.Count += st.Count
			g.tickStats.systemStats[name] = acc
		}
	}
	collectDuration := time.Since(collectStart)
	deadObserverTimeoutStart := time.Now()
	g.enforceDeadObserverTimeouts(ts.UnixMs)
	deadObserverTimeoutDuration := time.Since(deadObserverTimeoutStart)

	duration := time.Since(start)

	// Accumulate game-level timing (not through shards to avoid duplication)
	g.accumulateStat("ShardScheduling", schedDuration)
	g.accumulateStat("StatsCollect", collectDuration)
	g.accumulateStat("DeadObserverTimeouts", deadObserverTimeoutDuration)

	unaccounted := duration - schedDuration - collectDuration - deadObserverTimeoutDuration
	if unaccounted < 0 {
		unaccounted = 0
	}
	g.accumulateStat("Unaccounted", unaccounted)

	// Accumulate per-shard execution times
	for _, sd := range schedResult.ShardDurations {
		g.accumulateStat(fmt.Sprintf("Shard%d", sd.Layer), sd.Duration)
	}

	// Collect statistics
	g.tickStats.durationSum += duration
	g.tickStats.count++

	// Log every 5 seconds if stats are enabled
	if time.Since(g.tickStats.lastLog) >= 5*time.Second {
		if g.tickStats.count > 0 && g.enableStats {
			avgDuration := g.tickStats.durationSum / time.Duration(g.tickStats.count)

			// Build per-system average fields
			sysFields := make([]zap.Field, 0, len(g.tickStats.systemStats))
			for _, st := range g.tickStats.systemStats {
				if st.Count > 0 {
					sysFields = append(sysFields, zap.Duration(st.Name, st.DurationSum/time.Duration(st.Count)))
				}
			}

			fields := []zap.Field{
				zap.Uint64("ticks", g.tickStats.count),
				zap.Duration("avg", avgDuration),
				zap.Duration("min", g.tickStats.minDuration),
				zap.Duration("max", g.tickStats.maxDuration),
			}
			fields = append(fields, sysFields...)

			g.logger.Info("Game tick statistics (5s)", fields...)
		}

		// Reset statistics
		g.tickStats = tickStats{
			lastLog:     time.Now(),
			minDuration: time.Hour, // Initialize with large value
			systemStats: make(map[string]ecs.SystemTimingStat),
		}
	}

	// Update min/max for current period
	if duration < g.tickStats.minDuration {
		g.tickStats.minDuration = duration
	}
	if duration > g.tickStats.maxDuration {
		g.tickStats.maxDuration = duration
	}
}

func (g *Game) enforceDeadObserverTimeouts(nowUnixMs int64) {
	if g == nil || g.shardManager == nil {
		return
	}
	if nowUnixMs <= 0 {
		nowUnixMs = time.Now().UnixMilli()
	}

	expired := make([]*network.Client, 0, 8)
	for _, shard := range g.shardManager.GetShards() {
		if shard == nil {
			continue
		}
		shard.ClientsMu.RLock()
		for _, client := range shard.Clients {
			if client == nil {
				continue
			}
			deadlineUnixMs := client.DeadObserverDeadlineUnixMs.Load()
			if isDeadObserverDeadlineExpired(deadlineUnixMs, nowUnixMs) {
				expired = append(expired, client)
			}
		}
		shard.ClientsMu.RUnlock()
	}

	for _, client := range expired {
		client.Close()
	}
}

func isPayloadAllowedWhileDeadObserver(payload any) bool {
	_, isPing := payload.(*netproto.ClientMessage_Ping)
	return isPing
}

func isDeadObserverDeadlineExpired(deadlineUnixMs int64, nowUnixMs int64) bool {
	return deadlineUnixMs > 0 && nowUnixMs >= deadlineUnixMs
}

func (g *Game) Stop() error {
	g.logger.Info("Stopping game...")
	g.setState(GameStateStopping)
	shutdownAt := g.clock.WallNow()

	g.cancel()
	g.stopPeriodicServerTimePersist()

	g.logger.Info("Stopping networkServer")
	g.networkServer.Stop()
	// Network handlers can no longer launch logins. The tracked game loop waits
	// for shard commands, so their transfer launches precede its Done as well.
	// Finish all owning calls before stopping the chunks they may still need.
	g.wg.Wait()
	if g.playerActivity != nil {
		g.playerActivity.stop()
	}
	g.recordShutdownDisconnects(shutdownAt)
	g.logger.Info("Stopping shardManager")
	shutdownErr := g.shardManager.Stop()
	g.logger.Info("Stopping entityIDManager")
	g.entityIDManager.Stop()

	g.persistServerTimeSnapshot("shutdown")

	g.setState(GameStateStopped)
	g.logger.Info("Game stopped")
	return shutdownErr
}

func (g *Game) ShardManager() *ShardManager {
	return g.shardManager
}

func (g *Game) EntityIDManager() *EntityIDManager {
	return g.entityIDManager
}

func (g *Game) NetworkServer() *network.Server {
	return g.networkServer
}

func (g *Game) CurrentTick() uint64 {
	g.timeStateMu.RLock()
	defer g.timeStateMu.RUnlock()
	return g.currentTick
}

func (g *Game) State() GameState {
	return g.getState()
}

func (g *Game) Stats() GameStats {
	connectedClients := g.networkServer.ClientCount()

	totalPlayers := 0
	for _, shard := range g.shardManager.shards {
		shard.mu.RLock()
		charEntities := ecs.GetResource[ecs.CharacterEntities](shard.world)
		totalPlayers += len(charEntities.Map)
		shard.mu.RUnlock()
	}

	avgTickDuration := time.Duration(0)
	if g.tickStats.count > 0 {
		avgTickDuration = g.tickStats.durationSum / time.Duration(g.tickStats.count)
	}

	return GameStats{
		ConnectedClients: connectedClients,
		TotalPlayers:     totalPlayers,
		CurrentTick:      g.CurrentTick(),
		TickRate:         g.tickRate,
		AvgTickDuration:  avgTickDuration,
	}
}

func (g *Game) startPeriodicServerTimePersist() {
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})

	g.timePersistStopCh = stopCh
	g.timePersistDoneCh = doneCh

	go func() {
		defer close(doneCh)

		ticker := time.NewTicker(serverTimePersistInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				g.persistServerTimeSnapshot("periodic")
			case <-stopCh:
				return
			case <-g.ctx.Done():
				return
			}
		}
	}()
}

func (g *Game) stopPeriodicServerTimePersist() {
	stopCh := g.timePersistStopCh
	doneCh := g.timePersistDoneCh
	g.timePersistStopCh = nil
	g.timePersistDoneCh = nil

	if stopCh != nil {
		close(stopCh)
	}
	if doneCh != nil {
		<-doneCh
	}
}

func (g *Game) persistServerTimeSnapshot(reason string) {
	if g.serverTimeManager == nil {
		return
	}

	snapshot := g.serverTimeSnapshot()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := g.serverTimeManager.PersistState(ctx, snapshot); err != nil {
		g.logger.Error("Failed to persist server time state",
			zap.String("reason", reason),
			zap.Uint64("tick_total", snapshot.InitialTick),
			zap.Int64("runtime_seconds_total", snapshot.RuntimeSecondsTotal),
			zap.Error(err),
		)
		return
	}

	if reason == "shutdown" {
		g.logger.Info("Persisted server time state on shutdown",
			zap.Uint64("tick_total", snapshot.InitialTick),
			zap.Int64("runtime_seconds_total", snapshot.RuntimeSecondsTotal),
		)
	}
}

func (g *Game) serverTimeSnapshot() timeutil.ServerTimeBootstrap {
	g.timeStateMu.RLock()
	defer g.timeStateMu.RUnlock()
	return timeutil.ServerTimeBootstrap{
		InitialTick:         g.currentTick,
		RuntimeSecondsTotal: g.runtimeSecondsTotal,
	}
}
