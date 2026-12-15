package game

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	constt "origin/internal/const"
	"origin/internal/core"
	"origin/internal/ecs"
	"origin/internal/ecs/components"
	"origin/internal/ecs/systems"
	"origin/internal/entityhealth"
	"origin/internal/eventbus"
	"origin/internal/game/behaviors/contracts"
	"origin/internal/game/inventory"
	"origin/internal/game/lifecycle"
	gameworld "origin/internal/game/world"
	netproto "origin/internal/network/proto"
	"origin/internal/objectdefs"
	"origin/internal/playerstate"
	"origin/internal/timeutil"
	"origin/internal/types"

	"go.uber.org/zap"
)

const (
	defaultGiveCount    uint32 = 1
	defaultGiveQuality  uint32 = 10
	defaultSpawnQuality uint32 = 10
)

// AdminSpawnChunkProvider gives the admin handler access to chunk data for spawn validation.
type AdminSpawnChunkProvider interface {
	GetEntityActiveChunks(entityID types.EntityID) []*core.Chunk
	GetChunk(coord types.ChunkCoord) *core.Chunk
	AddStaticToChunkSpatial(handle types.Handle, chunkX, chunkY, x, y int)
}

// AdminVisionForcer forces immediate vision recalculation for an observer.
type AdminVisionForcer interface {
	ForceUpdateForObserver(w *ecs.World, observerHandle types.Handle)
}

// ChatAdminCommandHandler processes admin slash-commands received from chat.
// Implements systems.AdminCommandHandler.
type ChatAdminCommandHandler struct {
	inventoryExecutor     *inventory.InventoryExecutor
	inventoryResultSender systems.InventoryResultSender
	chatDelivery          systems.ChatDeliveryService
	alertSender           AdminAlertSender
	entityIDAllocator     inventory.EntityIDAllocator
	chunkProvider         AdminSpawnChunkProvider
	visionForcer          AdminVisionForcer
	teleportExecutor      AdminTeleportExecutor
	timeExecutor          AdminTimeExecutor
	objectDeleter         gameworld.ObjectDeleter
	transientRemover      func(types.Handle) error
	containerCloseSender  AdminContainerCloseSender
	behaviorRegistry      contracts.BehaviorRegistry
	eventBus              *eventbus.EventBus
	logger                *zap.Logger
	lifeDeathFactor       float64
	allowRevive           bool
	interrupt             func(*ecs.World, types.EntityID, types.Handle)
}

// AdminAlertSender sends direct error/warning packets to a single player.
type AdminAlertSender interface {
	SendError(entityID types.EntityID, errorCode netproto.ErrorCode, message string)
	SendWarning(entityID types.EntityID, warningCode netproto.WarningCode, message string)
}

// AdminTeleportExecutor handles full player teleport transfer flow.
type AdminTeleportExecutor interface {
	RequestAdminTeleport(playerID types.EntityID, sourceLayer int, targetX, targetY int, targetLayer *int) error
}

// AdminTimeExecutor queues a server-wide runtime adjustment for the next tick.
type AdminTimeExecutor interface {
	RequestAdminAddTime(seconds int64) error
}

type AdminContainerCloseSender interface {
	SendContainerClosed(entityID types.EntityID, ref *netproto.InventoryRef)
}

func NewChatAdminCommandHandler(
	inventoryExecutor *inventory.InventoryExecutor,
	inventoryResultSender systems.InventoryResultSender,
	chatDelivery systems.ChatDeliveryService,
	alertSender AdminAlertSender,
	entityIDAllocator inventory.EntityIDAllocator,
	chunkProvider AdminSpawnChunkProvider,
	visionForcer AdminVisionForcer,
	behaviorRegistry contracts.BehaviorRegistry,
	eventBus *eventbus.EventBus,
	logger *zap.Logger,
) *ChatAdminCommandHandler {
	return &ChatAdminCommandHandler{
		inventoryExecutor:     inventoryExecutor,
		inventoryResultSender: inventoryResultSender,
		chatDelivery:          chatDelivery,
		alertSender:           alertSender,
		entityIDAllocator:     entityIDAllocator,
		chunkProvider:         chunkProvider,
		visionForcer:          visionForcer,
		behaviorRegistry:      behaviorRegistry,
		eventBus:              eventBus,
		logger:                logger,
		lifeDeathFactor:       1,
		allowRevive:           false,
	}
}

func (h *ChatAdminCommandHandler) SetTeleportExecutor(executor AdminTeleportExecutor) {
	h.teleportExecutor = executor
}

func (h *ChatAdminCommandHandler) SetTimeExecutor(executor AdminTimeExecutor) {
	h.timeExecutor = executor
}

func (h *ChatAdminCommandHandler) SetObjectDeleter(deleter gameworld.ObjectDeleter) {
	h.objectDeleter = deleter
}

func (h *ChatAdminCommandHandler) SetTransientObjectRemover(remove func(types.Handle) error) {
	h.transientRemover = remove
}

func (h *ChatAdminCommandHandler) SetContainerCloseSender(sender AdminContainerCloseSender) {
	h.containerCloseSender = sender
}

func (h *ChatAdminCommandHandler) SetLifeDeathFactor(value float64) {
	if value <= 0 {
		h.lifeDeathFactor = 1
		return
	}
	h.lifeDeathFactor = value
}

func (h *ChatAdminCommandHandler) SetAllowReviveCommand(allow bool) {
	h.allowRevive = allow
}

// HandleCommand parses and executes an admin command.
// Returns true for any slash command, including unknown commands, and false for ordinary text.
func (h *ChatAdminCommandHandler) HandleCommand(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
	text string,
) bool {
	parts := strings.Fields(text)
	if len(parts) == 0 || !strings.HasPrefix(parts[0], "/") {
		return false
	}

	switch parts[0] {
	case "/give":
		h.handleGive(w, playerID, playerHandle, parts[1:])
		return true
	case "/spawn":
		h.handleSpawn(w, playerID, parts[1:])
		return true
	case "/tp":
		h.handleTeleport(w, playerID, parts[1:])
		return true
	case "/online":
		h.handleOnline(w, playerID)
		return true
	case "/time":
		h.handleTime(w, playerID)
		return true
	case "/addtime":
		h.handleAddTime(playerID, parts[1:])
		return true
	case "/pos":
		h.handlePosition(w, playerID, playerHandle)
		return true
	case "/error":
		h.handleError(playerID, parts[1:])
		return true
	case "/warn":
		h.handleWarn(playerID, parts[1:])
		return true
	case "/stamina":
		h.handleStamina(w, playerID, playerHandle, parts[1:])
		return true
	case "/energy":
		h.handleEnergy(w, playerID, playerHandle, parts[1:])
		return true
	case "/shp":
		h.handleSHP(w, playerID, playerHandle, parts[1:])
		return true
	case "/hhp":
		h.handleHHP(w, playerID, playerHandle, parts[1:])
		return true
	case "/damage":
		h.handleDamage(w, playerID, playerHandle, parts[1:])
		return true
	case "/health":
		h.handleHealthSnapshot(w, playerID, playerHandle)
		return true
	case "/info":
		h.handleObjectInfo(w, playerID, parts[1:])
		return true
	case "/destroy":
		h.handleDestroy(w, playerID, parts[1:])
		return true
	case "/revive":
		h.handleRevive(w, playerID, playerHandle)
		return true
	default:
		h.sendSystemMessage(playerID, "Unknown command: "+parts[0])
		return true
	}
}

// handleAddTime processes: /addtime <seconds>
func (h *ChatAdminCommandHandler) handleAddTime(playerID types.EntityID, args []string) {
	if len(args) != 1 {
		h.sendSystemMessage(playerID, "usage: /addtime <seconds>")
		return
	}
	seconds, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || seconds <= 0 {
		h.sendSystemMessage(playerID, "invalid seconds: "+args[0]+"; expected a positive integer")
		return
	}
	if h.timeExecutor == nil {
		h.sendSystemMessage(playerID, "runtime service unavailable")
		return
	}
	if err := h.timeExecutor.RequestAdminAddTime(seconds); err != nil {
		h.sendSystemMessage(playerID, "addtime failed: "+err.Error())
		return
	}
	h.sendSystemMessage(playerID, fmt.Sprintf("Queued +%d runtime seconds; applies next tick.", seconds))
	h.logger.Info("Admin /addtime queued",
		zap.Uint64("player_id", uint64(playerID)),
		zap.Int64("seconds", seconds))
}

// handleGive processes: /give <item_key> [count] [quality]
func (h *ChatAdminCommandHandler) handleGive(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
	args []string,
) {
	if playerstate.ItemsLocked(w, playerHandle) {
		if sender, ok := h.alertSender.(interface {
			SendMiniAlert(types.EntityID, *netproto.S2C_MiniAlert)
		}); ok {
			sender.SendMiniAlert(playerID, &netproto.S2C_MiniAlert{ReasonCode: playerstate.ItemsLockedReason, Severity: netproto.AlertSeverity_ALERT_SEVERITY_WARNING})
		}
		return
	}

	if len(args) == 0 {
		h.sendSystemMessage(playerID, "usage: /give <item_key> [count] [quality]")
		return
	}

	itemKey := args[0]
	count := defaultGiveCount
	quality := defaultGiveQuality

	if len(args) >= 2 {
		if v, err := strconv.ParseUint(args[1], 10, 32); err == nil && v > 0 {
			count = uint32(v)
		} else {
			h.sendSystemMessage(playerID, "invalid count: "+args[1])
			return
		}
	}

	if len(args) >= 3 {
		if v, err := strconv.ParseUint(args[2], 10, 32); err == nil {
			quality = uint32(v)
		} else {
			h.sendSystemMessage(playerID, "invalid quality: "+args[2])
			return
		}
	}

	result := h.inventoryExecutor.GiveItem(w, playerID, playerHandle, itemKey, count, quality)
	if !result.Success {
		h.sendSystemMessage(playerID, "give failed: "+result.Message)
		h.logger.Warn("Admin /give failed",
			zap.Uint64("player_id", uint64(playerID)),
			zap.String("item_key", itemKey),
			zap.String("reason", result.Message))
		return
	}

	// Send inventory update to client
	if len(result.UpdatedContainers) > 0 {
		h.sendInventoryUpdate(w, playerID, result)
	}
	if result.DiscoveryLPGained > 0 {
		if expSender, ok := h.alertSender.(interface {
			SendExpGained(entityID types.EntityID, gained *netproto.S2C_ExpGained)
		}); ok {
			lp := result.DiscoveryLPGained
			expSender.SendExpGained(playerID, &netproto.S2C_ExpGained{
				EntityId: uint64(playerID),
				Lp:       &lp,
			})
		}
	}

	h.sendSystemMessage(playerID, fmt.Sprintf("gave %s x%d q%d — %s", itemKey, count, quality, result.Message))

	h.logger.Info("Admin /give executed",
		zap.Uint64("player_id", uint64(playerID)),
		zap.String("item_key", itemKey),
		zap.Uint32("count", count),
		zap.Uint32("quality", quality),
		zap.String("result", result.Message))
}

// handleSpawn processes: /spawn <object_key> [quality]
func (h *ChatAdminCommandHandler) handleSpawn(
	w *ecs.World,
	playerID types.EntityID,
	args []string,
) {
	if len(args) == 0 {
		h.sendSystemMessage(playerID, "usage: /spawn <object_key> [quality]")
		return
	}

	objectKey := args[0]
	quality := defaultSpawnQuality

	if len(args) >= 2 {
		if v, err := strconv.ParseUint(args[1], 10, 32); err == nil {
			quality = uint32(v)
		} else {
			h.sendSystemMessage(playerID, "invalid quality: "+args[1])
			return
		}
	}

	def, ok := objectdefs.Global().GetByKey(objectKey)
	if !ok {
		h.sendSystemMessage(playerID, "unknown object key: "+objectKey)
		return
	}

	// /spawn and /tp click mode are mutually exclusive.
	ecs.GetResource[ecs.PendingAdminTeleport](w).Clear(playerID)
	ecs.GetResource[ecs.PendingAdminObjectInfo](w).Clear(playerID)
	ecs.GetResource[ecs.PendingAdminDestroy](w).Clear(playerID)

	pending := ecs.GetResource[ecs.PendingAdminSpawn](w)
	pending.Set(playerID, ecs.AdminSpawnEntry{
		ObjectKey: objectKey,
		DefID:     def.DefID,
		Quality:   quality,
	})

	h.sendSystemMessage(playerID, "Click on the map where the object should be spawned.")
	h.logger.Info("Admin /spawn pending",
		zap.Uint64("player_id", uint64(playerID)),
		zap.String("object_key", objectKey),
		zap.Uint32("quality", quality))
}

// handleTeleport processes:
//
//	/tp
//	/tp <x> <y>
//	/tp <x> <y> <layer>
func (h *ChatAdminCommandHandler) handleTeleport(
	w *ecs.World,
	playerID types.EntityID,
	args []string,
) {
	if playerstate.IsIncapacitated(w, w.GetHandleByEntityID(playerID)) {
		h.sendSystemMessage(playerID, "cannot teleport during KO or while lying")
		return
	}
	if h.teleportExecutor == nil {
		h.sendSystemMessage(playerID, "teleport service unavailable")
		return
	}

	switch len(args) {
	case 0:
		// /tp click mode (current layer only)
		ecs.GetResource[ecs.PendingAdminSpawn](w).Clear(playerID)
		ecs.GetResource[ecs.PendingAdminObjectInfo](w).Clear(playerID)
		ecs.GetResource[ecs.PendingAdminDestroy](w).Clear(playerID)
		ecs.GetResource[ecs.PendingAdminTeleport](w).Set(playerID)
		h.sendSystemMessage(playerID, "Click on the map where you want to teleport.")
		h.logger.Info("Admin /tp pending click", zap.Uint64("player_id", uint64(playerID)))
		return
	case 1:
		h.sendSystemMessage(playerID, "missing y coordinate: usage /tp <x> <y> [layer]")
		return
	case 2, 3:
		x, err := strconv.Atoi(args[0])
		if err != nil {
			h.sendSystemMessage(playerID, "invalid x: "+args[0])
			return
		}
		y, err := strconv.Atoi(args[1])
		if err != nil {
			h.sendSystemMessage(playerID, "invalid y: "+args[1])
			return
		}

		var targetLayer *int
		if len(args) == 3 {
			layer, layerErr := strconv.Atoi(args[2])
			if layerErr != nil {
				h.sendSystemMessage(playerID, "invalid layer: "+args[2])
				return
			}
			targetLayer = &layer
		}

		// Any explicit /tp clears deferred states to avoid ambiguous click actions.
		ecs.GetResource[ecs.PendingAdminSpawn](w).Clear(playerID)
		ecs.GetResource[ecs.PendingAdminTeleport](w).Clear(playerID)
		ecs.GetResource[ecs.PendingAdminObjectInfo](w).Clear(playerID)
		ecs.GetResource[ecs.PendingAdminDestroy](w).Clear(playerID)

		if err := h.teleportExecutor.RequestAdminTeleport(playerID, w.Layer, x, y, targetLayer); err != nil {
			h.sendSystemMessage(playerID, "teleport failed: "+err.Error())
			return
		}

		if targetLayer != nil {
			h.sendSystemMessage(playerID, fmt.Sprintf("Teleport requested to (%d, %d) layer %d.", x, y, *targetLayer))
		} else {
			h.sendSystemMessage(playerID, fmt.Sprintf("Teleport requested to (%d, %d).", x, y))
		}
		return
	default:
		h.sendSystemMessage(playerID, "usage: /tp | /tp <x> <y> [layer]")
		return
	}
}

// ExecutePendingSpawn is called by NetworkCommandSystem when a player with a pending
// /spawn clicks on the map. It validates coordinates, creates the entity, and announces.
func (h *ChatAdminCommandHandler) ExecutePendingSpawn(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
	targetX, targetY float64,
) {
	pending := ecs.GetResource[ecs.PendingAdminSpawn](w)
	entry, ok := pending.Get(playerID)
	if !ok {
		return
	}
	pending.Clear(playerID)

	// Validate target is within one of the player's active chunks
	chunk := h.findActiveChunkForPoint(playerID, targetX, targetY)
	if chunk == nil {
		h.sendSystemMessage(playerID, "Target location is outside your active chunks.")
		h.logger.Warn("Admin /spawn: target outside active chunks",
			zap.Uint64("player_id", uint64(playerID)),
			zap.Float64("x", targetX), zap.Float64("y", targetY))
		return
	}

	def, ok := objectdefs.Global().GetByID(entry.DefID)
	if !ok {
		h.sendSystemMessage(playerID, "object definition no longer valid")
		return
	}

	newID := h.entityIDAllocator.GetFreeID()
	chunkX := int(targetX) / constt.ChunkWorldSize
	chunkY := int(targetY) / constt.ChunkWorldSize

	// Resolve region/layer from the chunk
	region := chunk.Region
	layer := chunk.Layer

	hp := def.HP

	handle := gameworld.SpawnEntityFromDef(w, def, gameworld.DefSpawnParams{
		EntityID:         newID,
		X:                targetX,
		Y:                targetY,
		Quality:          entry.Quality,
		Region:           region,
		Layer:            layer,
		InitReason:       contracts.ObjectBehaviorInitReasonSpawn,
		BehaviorRegistry: h.behaviorRegistry,
	})
	if handle == types.InvalidHandle {
		h.sendSystemMessage(playerID, "failed to spawn entity")
		return
	}
	ecs.AddComponent(w, handle, components.ChunkRef{
		CurrentChunkX: chunkX,
		CurrentChunkY: chunkY,
		PrevChunkX:    chunkX,
		PrevChunkY:    chunkY,
	})
	// Add to chunk spatial
	if def.IsStatic {
		h.chunkProvider.AddStaticToChunkSpatial(handle, chunkX, chunkY, int(targetX), int(targetY))
	} else {
		coord := types.ChunkCoord{X: chunkX, Y: chunkY}
		if c := h.chunkProvider.GetChunk(coord); c != nil {
			c.Spatial().AddDynamic(handle, int(targetX), int(targetY))
		}
	}

	// Instantiate inventories if the definition has container behavior
	if h.isContainerDef(def) {
		links := h.spawnObjectInventories(w, newID, def)
		ecs.AddComponent(w, handle, components.InventoryOwner{
			Inventories: links,
		})
	}

	if !def.Transient {
		chunk.MarkRawDataDirty()
	}
	ecs.MarkObjectBehaviorDirty(w, handle)

	// Force vision update for all players so the object appears immediately
	if h.visionForcer != nil {
		characterEntities := ecs.GetResource[ecs.CharacterEntities](w)
		for _, ce := range characterEntities.Map {
			if w.Alive(ce.Handle) {
				h.visionForcer.ForceUpdateForObserver(w, ce.Handle)
			}
		}
	}

	h.sendSystemMessage(playerID, fmt.Sprintf(
		"Object %s spawned at (%.0f, %.0f) id=%d hp=%d q=%d",
		entry.ObjectKey, targetX, targetY, newID, hp, entry.Quality,
	))
	h.logger.Info("Admin /spawn executed",
		zap.Uint64("player_id", uint64(playerID)),
		zap.String("object_key", entry.ObjectKey),
		zap.Uint64("new_id", uint64(newID)),
		zap.Float64("x", targetX),
		zap.Float64("y", targetY))
}

// ExecutePendingTeleport is called by NetworkCommandSystem when a player with a pending
// /tp click command clicks on map or entity.
func (h *ChatAdminCommandHandler) ExecutePendingTeleport(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
	targetX, targetY float64,
) {
	pending := ecs.GetResource[ecs.PendingAdminTeleport](w)
	if !pending.Get(playerID) {
		return
	}
	pending.Clear(playerID)
	if playerstate.IsIncapacitated(w, playerHandle) {
		h.sendSystemMessage(playerID, "cannot teleport during KO or while lying")
		return
	}

	if h.teleportExecutor == nil {
		h.sendSystemMessage(playerID, "teleport service unavailable")
		return
	}

	targetXI := int(math.Round(targetX))
	targetYI := int(math.Round(targetY))

	if err := h.teleportExecutor.RequestAdminTeleport(playerID, w.Layer, targetXI, targetYI, nil); err != nil {
		h.sendSystemMessage(playerID, "teleport failed: "+err.Error())
		return
	}

	h.sendSystemMessage(playerID, fmt.Sprintf("Teleport requested to (%d, %d).", targetXI, targetYI))
}

func (h *ChatAdminCommandHandler) handleObjectInfo(w *ecs.World, playerID types.EntityID, args []string) {
	if len(args) != 0 {
		h.sendSystemMessage(playerID, "usage: /info")
		return
	}

	ecs.GetResource[ecs.PendingAdminSpawn](w).Clear(playerID)
	ecs.GetResource[ecs.PendingAdminTeleport](w).Clear(playerID)
	ecs.GetResource[ecs.PendingAdminDestroy](w).Clear(playerID)
	ecs.GetResource[ecs.PendingAdminObjectInfo](w).Set(playerID)
	h.sendSystemMessage(playerID, "Click an object to inspect its current state.")
}

func (h *ChatAdminCommandHandler) handleDestroy(w *ecs.World, playerID types.EntityID, args []string) {
	if len(args) != 0 {
		h.sendSystemMessage(playerID, "usage: /destroy")
		return
	}
	ecs.GetResource[ecs.PendingAdminSpawn](w).Clear(playerID)
	ecs.GetResource[ecs.PendingAdminTeleport](w).Clear(playerID)
	ecs.GetResource[ecs.PendingAdminObjectInfo](w).Clear(playerID)
	ecs.GetResource[ecs.PendingAdminDestroy](w).Set(playerID)
	h.sendSystemMessage(playerID, "Click an object to permanently destroy it and all of its contents.")
}

// ExecutePendingDestroy consumes a pending /destroy command. targetID is zero
// when the administrator selected empty ground.
func (h *ChatAdminCommandHandler) ExecutePendingDestroy(w *ecs.World, playerID, targetID types.EntityID) {
	pending := ecs.GetResource[ecs.PendingAdminDestroy](w)
	if !pending.Get(playerID) {
		return
	}
	pending.Clear(playerID)

	if targetID == 0 {
		h.sendSystemMessage(playerID, "Object destruction requires clicking an object.")
		return
	}
	if _, isCharacter := ecs.GetResource[ecs.CharacterEntities](w).Map[targetID]; isCharacter {
		h.sendSystemMessage(playerID, "Players cannot be destroyed.")
		return
	}

	targetHandle := w.GetHandleByEntityID(targetID)
	if targetHandle == types.InvalidHandle || !w.Alive(targetHandle) {
		h.sendSystemMessage(playerID, "Object destruction target is unavailable.")
		return
	}
	if ecs.ObjectDestructionPending(w, targetHandle) || ecs.InventoryHandleReserved(w, targetHandle) {
		h.sendSystemMessage(playerID, "Object destruction target is unavailable.")
		return
	}
	info, hasInfo := ecs.GetComponent[components.EntityInfo](w, targetHandle)
	if h.objectDeleter == nil && (!hasInfo || !info.Transient) {
		h.sendSystemMessage(playerID, "Object destruction is unavailable.")
		return
	}
	if !hasInfo || info.Region <= 0 {
		h.sendSystemMessage(playerID, "Object destruction target is unavailable.")
		return
	}
	if !objectRemovalAllowed(h.behaviorRegistry, info.Behaviors) {
		h.sendSystemMessage(playerID, "This object cannot be destroyed.")
		return
	}
	if info.Transient {
		if h.transientRemover == nil {
			h.sendSystemMessage(playerID, "Object destruction is unavailable.")
			return
		}
		if err := h.transientRemover(targetHandle); err != nil {
			h.sendSystemMessage(playerID, "Object destruction failed.")
			return
		}
		h.sendSystemMessage(playerID, fmt.Sprintf("Destroyed object %d.", targetID))
		return
	}
	if err := h.objectDeleter.DeleteObject(info.Region, targetID); err != nil {
		h.logger.Error("Admin /destroy failed", zap.Uint64("target_id", uint64(targetID)), zap.Error(err))
		h.sendSystemMessage(playerID, "Object destruction failed.")
		return
	}
	h.closeDestroyedObjectInventories(w, targetID)
	h.removeDestroyedObjectFromSpatial(w, targetHandle, targetID, info)
	if !lifecycle.DeleteObject(w, targetID, targetHandle, lifecycle.DeleteObjectOptions{DeleteOwnedInventories: true}) {
		h.sendSystemMessage(playerID, "Object destruction target is unavailable.")
		return
	}
	invalidateEntityVisibility(w, info.Layer, targetHandle, targetID, h.eventBus)
	h.sendSystemMessage(playerID, fmt.Sprintf("Destroyed object %d.", targetID))
}

func (h *ChatAdminCommandHandler) closeDestroyedObjectInventories(w *ecs.World, objectID types.EntityID) {
	openState := ecs.GetResource[ecs.OpenContainerState](w)
	players := openState.PlayersByRoot[objectID]
	if len(players) == 0 {
		return
	}
	playerIDs := make([]types.EntityID, 0, len(players))
	for playerID := range players {
		playerIDs = append(playerIDs, playerID)
	}
	for _, playerID := range playerIDs {
		for _, ref := range openState.CloseAllForPlayer(playerID) {
			if h.containerCloseSender == nil {
				continue
			}
			h.containerCloseSender.SendContainerClosed(playerID, &netproto.InventoryRef{
				Kind:         netproto.InventoryKind(ref.Kind),
				OwnerId:      uint64(ref.OwnerID),
				InventoryKey: ref.Key,
			})
		}
	}
}

func (h *ChatAdminCommandHandler) removeDestroyedObjectFromSpatial(w *ecs.World, handle types.Handle, entityID types.EntityID, info components.EntityInfo) {
	if h.chunkProvider == nil {
		return
	}
	transform, hasTransform := ecs.GetComponent[components.Transform](w, handle)
	chunkRef, hasChunkRef := ecs.GetComponent[components.ChunkRef](w, handle)
	if !hasTransform || !hasChunkRef {
		return
	}
	chunk := h.chunkProvider.GetChunk(types.ChunkCoord{X: chunkRef.CurrentChunkX, Y: chunkRef.CurrentChunkY})
	if chunk == nil {
		return
	}
	if info.IsStatic {
		chunk.Spatial().RemoveStatic(handle, int(transform.X), int(transform.Y))
	} else {
		chunk.Spatial().RemoveDynamic(handle, int(transform.X), int(transform.Y))
	}
	chunk.MarkDeletedObjectID(entityID)
}

// ExecutePendingObjectInfo consumes a pending /info command. targetID is zero
// when the administrator selected empty ground.
func (h *ChatAdminCommandHandler) ExecutePendingObjectInfo(w *ecs.World, playerID, targetID types.EntityID) {
	pending := ecs.GetResource[ecs.PendingAdminObjectInfo](w)
	if !pending.Get(playerID) {
		return
	}
	pending.Clear(playerID)

	if targetID == 0 {
		h.sendSystemMessage(playerID, "Object inspection requires clicking an object.")
		return
	}

	targetHandle := w.GetHandleByEntityID(targetID)
	if targetHandle == types.InvalidHandle || !w.Alive(targetHandle) {
		h.sendSystemMessage(playerID, "Object inspection target is unavailable.")
		return
	}

	internalState, hasState := ecs.GetComponent[components.ObjectInternalState](w, targetHandle)
	if !hasState {
		h.sendSystemMessage(playerID, fmt.Sprintf("object %d has no mutable runtime state", targetID))
		return
	}
	runtimeState, hasRuntimeState := components.GetRuntimeObjectState(internalState)
	stationState, hasStationState := ecs.GetComponent[components.StationState](w, targetHandle)
	if !hasRuntimeState && !hasStationState {
		h.sendSystemMessage(playerID, fmt.Sprintf("object %d has no mutable runtime state", targetID))
		return
	}

	var behaviorStates map[string]any
	var station *components.StationPersistentState
	if hasRuntimeState {
		behaviorStates = runtimeState.Behaviors
		station = runtimeState.Station
	}
	if hasStationState {
		station = &components.StationPersistentState{
			CurrentState: stationState.CurrentState,
			Values:       stationState.Values,
			Resources:    stationState.Resources,
		}
	}

	report, err := json.Marshal(adminObjectRuntimeReport{
		EntityID:  uint64(targetID),
		Flags:     internalState.Flags,
		IsDirty:   internalState.IsDirty,
		Behaviors: behaviorStates,
		Station:   station,
	})
	if err != nil {
		h.sendSystemMessage(playerID, fmt.Sprintf("object %d runtime state cannot be serialized: %v", targetID, err))
		return
	}
	h.sendSystemMessage(playerID, string(report))
}

type adminObjectRuntimeReport struct {
	EntityID  uint64                             `json:"entity_id"`
	Flags     []string                           `json:"flags,omitempty"`
	IsDirty   bool                               `json:"is_dirty"`
	Behaviors map[string]any                     `json:"behaviors,omitempty"`
	Station   *components.StationPersistentState `json:"station,omitempty"`
}

// handleOnline processes: /online - displays current online players count
func (h *ChatAdminCommandHandler) handleOnline(
	w *ecs.World,
	playerID types.EntityID,
) {
	characterEntities := ecs.GetResource[ecs.CharacterEntities](w)

	onlineCount := len(characterEntities.Map)
	message := fmt.Sprintf("Online players: %d", onlineCount)

	h.sendSystemMessage(playerID, message)
	h.logger.Info("Admin /online executed",
		zap.Uint64("player_id", uint64(playerID)),
		zap.Int("online_count", onlineCount))
}

func (h *ChatAdminCommandHandler) handleTime(w *ecs.World, playerID types.EntityID) {
	runtimeSeconds := ecs.GetResource[ecs.TimeState](w).RuntimeSecondsTotal
	calendar, err := timeutil.GameCalendarFromRuntime(runtimeSeconds)
	if err != nil {
		h.sendSystemMessage(playerID, fmt.Sprintf("Game time unavailable: %v; runtime_seconds: %d", err, runtimeSeconds))
		return
	}
	h.sendSystemMessage(playerID, fmt.Sprintf("Year %d, Month %d, Day %d, %02d:%02d:%02d; runtime_seconds: %d",
		calendar.Year, calendar.Month, calendar.Day, calendar.Hour, calendar.Minute, calendar.Second, runtimeSeconds))
}

// handlePosition processes: /pos - displays the caller's current coordinates.
func (h *ChatAdminCommandHandler) handlePosition(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
) {
	transform, ok := ecs.GetComponent[components.Transform](w, playerHandle)
	if !ok {
		h.sendSystemMessage(playerID, "position unavailable")
		return
	}

	x := int(math.Round(transform.X))
	y := int(math.Round(transform.Y))
	h.sendSystemMessage(playerID, fmt.Sprintf("pos: %d, %d", x, y))
	h.logger.Info("Admin /pos executed",
		zap.Uint64("player_id", uint64(playerID)),
		zap.Int("x", x),
		zap.Int("y", y))
}

// handleError processes: /error <text>
func (h *ChatAdminCommandHandler) handleError(playerID types.EntityID, args []string) {
	if len(args) == 0 {
		h.sendSystemMessage(playerID, "usage: /error <text>")
		return
	}
	if h.alertSender == nil {
		h.sendSystemMessage(playerID, "error sender unavailable")
		return
	}

	message := strings.Join(args, " ")
	h.alertSender.SendError(playerID, netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, message)
	h.logger.Info("Admin /error executed",
		zap.Uint64("player_id", uint64(playerID)),
		zap.String("message", message))
}

// handleWarn processes: /warn <text>
func (h *ChatAdminCommandHandler) handleWarn(playerID types.EntityID, args []string) {
	if len(args) == 0 {
		h.sendSystemMessage(playerID, "usage: /warn <text>")
		return
	}
	if h.alertSender == nil {
		h.sendSystemMessage(playerID, "warning sender unavailable")
		return
	}

	message := strings.Join(args, " ")
	h.alertSender.SendWarning(playerID, netproto.WarningCode_WARN_INPUT_QUEUE_OVERFLOW, message)
	h.logger.Info("Admin /warn executed",
		zap.Uint64("player_id", uint64(playerID)),
		zap.String("message", message))
}

// handleStamina processes: /stamina <value>
func (h *ChatAdminCommandHandler) handleStamina(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
	args []string,
) {
	if len(args) == 0 {
		h.sendSystemMessage(playerID, "usage: /stamina <value>")
		return
	}

	value, err := strconv.ParseFloat(args[0], 64)
	if err != nil {
		h.sendSystemMessage(playerID, "invalid stamina value: "+args[0])
		return
	}

	// Set stamina
	ecs.MutateComponent[components.EntityStats](w, playerHandle, func(stats *components.EntityStats) bool {
		stats.Stamina = value
		return true
	})

	// Mark for immediate client update
	ecs.MarkPlayerStatsDirty(w, playerID, 0)

	h.sendSystemMessage(playerID, fmt.Sprintf("stamina set to %.2f", value))
	h.logger.Info("Admin /stamina executed",
		zap.Uint64("player_id", uint64(playerID)),
		zap.Float64("stamina", value))
}

// handleEnergy processes: /energy <value>
func (h *ChatAdminCommandHandler) handleEnergy(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
	args []string,
) {
	if len(args) == 0 {
		h.sendSystemMessage(playerID, "usage: /energy <value>")
		return
	}

	value, err := strconv.ParseFloat(args[0], 64)
	if err != nil {
		h.sendSystemMessage(playerID, "invalid energy value: "+args[0])
		return
	}

	// Set energy
	ecs.MutateComponent[components.EntityStats](w, playerHandle, func(stats *components.EntityStats) bool {
		stats.Energy = value
		return true
	})

	// Mark for immediate client update
	ecs.MarkPlayerStatsDirty(w, playerID, 0)

	h.sendSystemMessage(playerID, fmt.Sprintf("energy set to %.2f", value))
	h.logger.Info("Admin /energy executed",
		zap.Uint64("player_id", uint64(playerID)),
		zap.Float64("energy", value))
}

// handleSHP processes: /shp <value>
func (h *ChatAdminCommandHandler) handleSHP(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
	args []string,
) {
	if len(args) == 0 {
		h.sendSystemMessage(playerID, "usage: /shp <value>")
		return
	}

	value, err := strconv.ParseFloat(args[0], 64)
	if err != nil {
		h.sendSystemMessage(playerID, "invalid SHP value: "+args[0])
		return
	}

	if !ecs.MutateComponent[components.EntityHealth](w, playerHandle, func(health *components.EntityHealth) bool {
		mhp := resolveMaxHHPForHandle(w, playerHandle, h.lifeDeathFactor)
		shp, hhp := entityhealth.ClampHealth(value, health.HHP, mhp)
		health.SHP = shp
		health.HHP = hhp
		return true
	}) {
		h.sendSystemMessage(playerID, "health component missing")
		return
	}

	playerstate.ObserveHealthChange(w, playerID, playerHandle)
	h.sendSystemMessage(playerID, fmt.Sprintf("SHP set to %.2f", value))
}

// handleHHP processes: /hhp <value>
func (h *ChatAdminCommandHandler) handleHHP(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
	args []string,
) {
	if len(args) == 0 {
		h.sendSystemMessage(playerID, "usage: /hhp <value>")
		return
	}

	value, err := strconv.ParseFloat(args[0], 64)
	if err != nil {
		h.sendSystemMessage(playerID, "invalid HHP value: "+args[0])
		return
	}

	if !ecs.MutateComponent[components.EntityHealth](w, playerHandle, func(health *components.EntityHealth) bool {
		mhp := resolveMaxHHPForHandle(w, playerHandle, h.lifeDeathFactor)
		nextHHP := value
		if nextHHP < 0 {
			nextHHP = 0
		}
		if nextHHP > mhp {
			nextHHP = mhp
		}
		if health.SHP > nextHHP {
			health.SHP = nextHHP
		}
		if health.SHP < 0 {
			health.SHP = 0
		}
		health.HHP = nextHHP
		return true
	}) {
		h.sendSystemMessage(playerID, "health component missing")
		return
	}

	playerstate.ObserveHealthChange(w, playerID, playerHandle)
	h.sendSystemMessage(playerID, fmt.Sprintf("HHP set to %.2f", value))
}

// handleDamage processes: /damage <soft> [hard]
func (h *ChatAdminCommandHandler) handleDamage(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
	args []string,
) {
	if len(args) == 0 {
		h.sendSystemMessage(playerID, "usage: /damage <soft> [hard]")
		return
	}
	softDamage, err := strconv.ParseFloat(args[0], 64)
	if err != nil {
		h.sendSystemMessage(playerID, "invalid soft damage: "+args[0])
		return
	}
	hardDamage := 0.0
	if len(args) > 1 {
		hardDamage, err = strconv.ParseFloat(args[1], 64)
		if err != nil {
			h.sendSystemMessage(playerID, "invalid hard damage: "+args[1])
			return
		}
	}

	appliedDamage := false
	if !ecs.MutateComponent[components.EntityHealth](w, playerHandle, func(health *components.EntityHealth) bool {
		mhp := resolveMaxHHPForHandle(w, playerHandle, h.lifeDeathFactor)
		if mhp <= 0 {
			mhp = 1
		}
		previousSHP, previousHHP := health.SHP, health.HHP
		health.SHP, health.HHP, _, _ = entityhealth.ApplyDamage(health.SHP, health.HHP, mhp, softDamage, hardDamage)
		appliedDamage = health.SHP < previousSHP || health.HHP < previousHHP
		return true
	}) {
		h.sendSystemMessage(playerID, "health component missing")
		return
	}

	if appliedDamage && h.interrupt != nil {
		h.interrupt(w, playerID, playerHandle)
	}
	playerstate.ObserveHealthChange(w, playerID, playerHandle)
	h.sendSystemMessage(playerID, fmt.Sprintf("damage applied: soft=%.2f hard=%.2f", softDamage, hardDamage))
}

// handleRevive processes: /revive
func (h *ChatAdminCommandHandler) handleRevive(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
) {
	if !h.allowRevive {
		h.sendSystemMessage(playerID, "revive command is disabled")
		return
	}

	if !ecs.MutateComponent[components.EntityHealth](w, playerHandle, func(health *components.EntityHealth) bool {
		mhp := resolveMaxHHPForHandle(w, playerHandle, h.lifeDeathFactor)
		health.SHP = mhp
		health.HHP = mhp
		return true
	}) {
		h.sendSystemMessage(playerID, "health component missing")
		return
	}

	playerstate.ObserveHealthChange(w, playerID, playerHandle)
	h.sendSystemMessage(playerID, "revived")
}

func (h *ChatAdminCommandHandler) handleHealthSnapshot(
	w *ecs.World,
	playerID types.EntityID,
	playerHandle types.Handle,
) {
	health, hasHealth := ecs.GetComponent[components.EntityHealth](w, playerHandle)
	if !hasHealth {
		h.sendSystemMessage(playerID, "health component missing")
		return
	}
	mhp := resolveMaxHHPForHandle(w, playerHandle, h.lifeDeathFactor)
	h.sendSystemMessage(
		playerID,
		fmt.Sprintf(
			"health: shp=%.2f hhp=%.2f mhp=%.2f ko=%t",
			health.SHP,
			health.HHP,
			mhp,
			health.KOUntilUnixMs > 0,
		),
	)
}

// findActiveChunkForPoint returns the active chunk containing the given world point,
// or nil if the point is outside all of the player's active chunks.
func (h *ChatAdminCommandHandler) findActiveChunkForPoint(
	playerID types.EntityID,
	x, y float64,
) *core.Chunk {
	if h.chunkProvider == nil {
		return nil
	}

	chunks := h.chunkProvider.GetEntityActiveChunks(playerID)
	for _, chunk := range chunks {
		minX := float64(chunk.Coord.X * constt.ChunkWorldSize)
		minY := float64(chunk.Coord.Y * constt.ChunkWorldSize)
		maxX := minX + float64(constt.ChunkWorldSize)
		maxY := minY + float64(constt.ChunkWorldSize)
		if x >= minX && x < maxX && y >= minY && y < maxY {
			return chunk
		}
	}
	return nil
}

func (h *ChatAdminCommandHandler) isContainerDef(def *objectdefs.ObjectDef) bool {
	if def == nil || def.Components == nil || len(def.Components.Inventory) == 0 {
		return false
	}
	return def.HasBehavior("container")
}

func (h *ChatAdminCommandHandler) spawnObjectInventories(
	w *ecs.World,
	ownerID types.EntityID,
	def *objectdefs.ObjectDef,
) []components.InventoryLink {
	refIndex := ecs.GetResource[ecs.InventoryRefIndex](w)
	links := make([]components.InventoryLink, 0, len(def.Components.Inventory))

	for _, invDef := range def.Components.Inventory {
		kind := parseSpawnInventoryKind(invDef.Kind)
		containerHandle := w.SpawnWithoutExternalID()
		if containerHandle == types.InvalidHandle {
			continue
		}

		container := components.InventoryContainer{
			OwnerID: ownerID,
			Kind:    kind,
			Key:     invDef.Key,
			Version: 1,
			Width:   uint8(max(invDef.W, 0)),
			Height:  uint8(max(invDef.H, 0)),
			Items:   []components.InvItem{},
		}
		ecs.AddComponent(w, containerHandle, container)
		refIndex.Add(container.Kind, container.OwnerID, container.Key, containerHandle)
		links = append(links, components.InventoryLink{
			Kind:    container.Kind,
			Key:     container.Key,
			OwnerID: container.OwnerID,
			Handle:  containerHandle,
		})
	}

	return links
}

func parseSpawnInventoryKind(kind string) constt.InventoryKind {
	switch kind {
	case "hand":
		return constt.InventoryHand
	case "equipment":
		return constt.InventoryEquipment
	default:
		return constt.InventoryGrid
	}
}

// sendInventoryUpdate converts updated containers to proto and sends to the client.
func (h *ChatAdminCommandHandler) sendInventoryUpdate(
	w *ecs.World,
	playerID types.EntityID,
	result *inventory.GiveItemResult,
) {
	if h.inventoryResultSender == nil {
		return
	}

	states := h.inventoryExecutor.ConvertContainersToStates(w, result.UpdatedContainers)

	updated := make([]*netproto.InventoryState, 0, len(states))
	for _, st := range states {
		updated = append(updated, buildInventoryStateFromContainerState(st))
	}

	if len(updated) == 0 {
		return
	}

	// Admin commands are server-initiated and not tied to a client op-id.
	// Send plain inventory update so client revisions are refreshed deterministically.
	h.inventoryResultSender.SendInventoryUpdate(playerID, updated)
}

// sendSystemMessage sends a server-originated chat message to the player.
func (h *ChatAdminCommandHandler) sendSystemMessage(playerID types.EntityID, text string) {
	if h.chatDelivery == nil {
		return
	}
	h.chatDelivery.SendChatMessage(playerID, netproto.ChatChannel_CHAT_CHANNEL_LOCAL, 0, "[Server]", text)
}

// buildInventoryStateFromContainerState converts a systems.InventoryContainerState to proto.
func buildInventoryStateFromContainerState(cs systems.InventoryContainerState) *netproto.InventoryState {
	return systems.BuildInventoryStateProto(cs)
}

func (h *ChatAdminCommandHandler) SetActionInterrupter(interrupt func(*ecs.World, types.EntityID, types.Handle)) {
	h.interrupt = interrupt
}
