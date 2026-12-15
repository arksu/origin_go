package game

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"origin/internal/characterattrs"
	_const "origin/internal/const"
	"origin/internal/ecs"
	"origin/internal/ecs/components"
	"origin/internal/entityhealth"
	"origin/internal/entitystats"
	"origin/internal/eventbus"
	"origin/internal/game/hearth"
	"origin/internal/game/inventory"
	"origin/internal/network"
	netproto "origin/internal/network/proto"
	"origin/internal/objectdefs"
	"origin/internal/persistence/repository"
	"origin/internal/playerstate"
	"origin/internal/types"
	"time"

	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

type spawnPos struct {
	X, Y int
}

type loginSpawnCandidate struct {
	spawnPos
	Layer int
	Home  bool
}

var errCharacterTransferInFlight = errors.New("character transfer in progress")

func (g *Game) handleAuth(c *network.Client, sequence uint32, auth *netproto.C2S_Auth) {
	if !c.BeginAuthentication() {
		select {
		case <-c.Done():
			return
		default:
		}
		c.SendError(netproto.ErrorCode_ERROR_CODE_INVALID_REQUEST, "Already authenticated")
		return
	}
	defer c.EndAuthentication()
	g.logger.Debug("Auth request", zap.Uint64("client_id", c.ID), zap.String("token", auth.Token))

	if auth.Token == "" {
		g.sendAuthResult(c, sequence, false, "Empty token")
		return
	}

	var character repository.Character
	var err error
	var waitCtx context.Context

	// Use transaction with FOR UPDATE lock to prevent race conditions
	for {
		authCtx := g.ctx
		if waitCtx != nil {
			authCtx = waitCtx
			select {
			case <-c.Done():
				return
			default:
			}
		}
		var transferDone <-chan struct{}
		err = g.db.WithTx(authCtx, func(q *repository.Queries) error {
			var err error
			character, err = q.GetCharacterByTokenForUpdate(authCtx, sql.NullString{String: auth.Token, Valid: true})
			if err != nil {
				return err
			}

			// Check if token is expired
			if character.TokenExpiresAt.Valid && character.TokenExpiresAt.Time.Before(time.Now()) {
				return fmt.Errorf("token expired")
			}

			// Check if character is already online
			if character.IsOnline.Valid && character.IsOnline.Bool {
				return fmt.Errorf("character already online")
			}

			g.transferMu.Lock()
			transferDone = g.transferInFlight[types.EntityID(character.ID)]
			g.transferMu.Unlock()
			if transferDone != nil {
				return errCharacterTransferInFlight
			}

			normalizedAttributes, changed := characterattrs.FromRaw(character.Attributes)
			rawAttributes, err := characterattrs.Marshal(normalizedAttributes)
			if err != nil {
				return fmt.Errorf("marshal character attributes: %w", err)
			}
			if changed {
				if err := q.UpdateCharacterAttributes(authCtx, repository.UpdateCharacterAttributesParams{
					ID:         character.ID,
					Attributes: rawAttributes,
				}); err != nil {
					return fmt.Errorf("update character attributes: %w", err)
				}
			}
			character.Attributes = rawAttributes

			// Update character: set is_online=true where is_online=false
			if err := q.SetCharacterOnline(authCtx, character.ID); err != nil {
				return fmt.Errorf("set character online: %w", err)
			}

			return nil
		})
		if !errors.Is(err, errCharacterTransferInFlight) {
			break
		}
		// Release the character row before waiting: transfer completion persists
		// its final position through that same row. Retry auth with fresh data.
		if waitCtx == nil {
			var cancelWait context.CancelFunc
			waitCtx, cancelWait = context.WithTimeout(g.ctx, g.cfg.Game.SpawnTimeout)
			defer cancelWait() // One deadline covers all transfer waits and auth retries.
		}
		select {
		case <-c.Done():
			return
		case <-waitCtx.Done():
			g.sendAuthResult(c, sequence, false, "Character transfer timed out")
			return
		case <-transferDone:
		}
	}

	if err != nil {
		if waitCtx != nil && errors.Is(err, context.DeadlineExceeded) {
			g.sendAuthResult(c, sequence, false, "Character transfer timed out")
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			g.sendAuthResult(c, sequence, false, "Invalid token")
			return
		}
		errMsg := err.Error()
		if errMsg == "token expired" {
			g.sendAuthResult(c, sequence, false, "Token expired")
			return
		}
		if errMsg == "character already online" {
			g.sendAuthResult(c, sequence, false, "Character already online")
			return
		}
		g.logger.Error("Failed to authenticate character", zap.Uint64("client_id", c.ID), zap.Error(err))
		g.sendAuthResult(c, sequence, false, "Database error")
		return
	}

	// Set character as online and update client association
	c.CharacterID = types.EntityID(character.ID)
	c.SetLayer(character.Layer)
	// Client is not yet in world during spawn attempts
	c.InWorld.Store(false)
	if g.playerActivity != nil {
		g.playerActivity.beginSession(c.CharacterID, c.ID, character.OnlineTime)
	}

	g.logger.Info("Character authenticated", zap.Uint64("client_id", c.ID), zap.Int64("character_id", character.ID), zap.String("character_name", character.Name))

	if !g.sendAuthenticatedBootstrap(c, sequence) {
		return
	}

	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		g.spawnAndLogin(c, character)
	}()
}

func (g *Game) sendAuthResult(c *network.Client, sequence uint32, success bool, errorMsg string) bool {
	result := &netproto.S2C_AuthResult{
		Success:      success,
		ErrorMessage: errorMsg,
	}

	response := &netproto.ServerMessage{
		Sequence: sequence,
		Payload: &netproto.ServerMessage_AuthResult{
			AuthResult: result,
		},
	}

	data, err := proto.Marshal(response)
	if err != nil {
		g.logger.Error("Failed to marshal auth result", zap.Uint64("client_id", c.ID), zap.Error(err))
		c.Close()
		return false
	}

	if !c.SendCritical(data) {
		c.Close()
		return false
	}
	return true
}

func (g *Game) spawnAndLogin(c *network.Client, character repository.Character) {
	ctx, cancel := context.WithTimeout(context.Background(), g.cfg.Game.SpawnTimeout)
	defer cancel()

	go func() {
		select {
		case <-c.Done():
			cancel()
		case <-ctx.Done():
		}
	}()

	select {
	case <-c.Done():
		g.logger.Debug("Client disconnected before spawn", zap.Uint64("client_id", c.ID))
		return
	default:
	}

	shard := g.shardManager.GetShard(character.Layer)
	if shard == nil {
		g.logger.Error("Shard not found for layer", zap.Int("layer", character.Layer), zap.Int64("character_id", character.ID))
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Spawn failed: invalid layer")
		return
	}

	playerEntityID := types.EntityID(character.ID)
	if err := g.loadPlayerHearth(playerEntityID); err != nil {
		g.logger.Error("Failed to load player hearth", zap.Int64("character_id", character.ID), zap.Error(err))
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Spawn failed: hearth data unavailable")
		return
	}
	g.rememberCharacterPing(playerEntityID, character.LastPingAt)

	select {
	case <-c.Done():
		return
	case <-ctx.Done():
		c.SendError(netproto.ErrorCode_ERROR_CODE_TIMEOUT_EXCEEDED, "Spawn timeout")
		return
	default:
	}

	// Check if entity is detached (reconnect scenario)
	if g.tryReattachPlayer(c, shard, playerEntityID, character) {
		return
	}
	// Hearth fallback can leave a detached surface body while the saved row
	// still names its old layer. Reuse that body on reconnect instead of spawning
	// another from the stale saved position.
	if surface := g.shardManager.GetShard(hearth.SurfaceLayer); surface != nil && surface != shard {
		if g.tryReattachPlayer(c, surface, playerEntityID, character) {
			return
		}
	}

	// Normal spawn flow
	normalizedAttributes, _ := characterattrs.FromRaw(character.Attributes)
	profileExperience, profileSkills, profileDiscovery := loadCharacterProfileData(character, g.logger)
	candidates := g.generateLoginSpawnCandidates(character)
	sourceShard := shard
	var runtime *playerRuntimeState
	if cached, exists := sourceShard.offlineHealth.Load(playerEntityID); exists {
		state, valid := cached.(playerRuntimeState)
		if !valid {
			c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Spawn failed: invalid runtime state")
			return
		}
		runtime = &state
	}
	spawned := false
	attached := false

	for _, pos := range candidates {
		select {
		case <-ctx.Done():
			c.SendError(netproto.ErrorCode_ERROR_CODE_TIMEOUT_EXCEEDED, "Spawn timeout")
			return
		default:
		}

		targetShard := g.shardManager.GetShard(pos.Layer)
		candidateCharacter := character
		candidateCharacter.Layer = pos.Layer
		finalize := func(handle types.Handle, actual repository.Character) {
			charEntities := ecs.GetResource[ecs.CharacterEntities](targetShard.world)
			nextSaveAt := g.clock.GameNow().Add(g.cfg.Game.PlayerSaveInterval)
			charEntities.Add(playerEntityID, handle, nextSaveAt)
			if ctx.Err() == nil && g.attachClientToWorldLocked(targetShard, c, playerEntityID, actual, handle) {
				g.ensureObserverVisibilityImmediate(targetShard.world, handle)
				attached = true
				return
			}
			targetShard.queuePlayerLogoutLocked(playerEntityID, handle, ecs.GetResource[ecs.TimeState](targetShard.world).Now, time.Duration(targetShard.cfg.Game.DisconnectDelay)*time.Second)
		}
		var handle types.Handle
		var spawnErr error
		if pos.Home {
			handle, candidateCharacter, spawnErr = g.spawnPlayerAtResolvedDestination(ctx, targetShard, candidateCharacter, runtime,
				func(target *Shard) (playerSpawnDestination, error) {
					return resolveHearthSpawnDestinationLocked(target, playerEntityID)
				},
				func(target *Shard, destination playerSpawnDestination) error {
					return validateHearthSpawnDestinationLocked(target, playerEntityID, destination)
				}, SpawnCollisionPolicy{}, finalize)
			if errors.Is(spawnErr, ErrSpawnDestinationUnavailable) {
				spawnErr = nil // An unavailable home falls through to ordinary candidates.
			}
		} else {
			if err := targetShard.PrepareEntityAOI(ctx, playerEntityID, pos.X, pos.Y); err != nil {
				g.logger.Error("Failed to prepare AOI for player",
					zap.Uint64("client_id", c.ID),
					zap.Int64("character_id", character.ID),
					zap.Error(err),
				)
				c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Spawn failed: AOI preparation error")
				return
			}
			setupFunc := g.buildPlayerSetupWithRuntimeFunc(ctx, candidateCharacter, pos.spawnPos, normalizedAttributes, profileExperience, profileSkills, profileDiscovery, runtime)
			candidateCharacter.X, candidateCharacter.Y = pos.X, pos.Y
			func() {
				targetShard.mu.Lock()
				defer targetShard.unlockAndCompletePermanentDeaths()
				handle, spawnErr = targetShard.trySpawnPlayerWithPolicyLocked(pos.X, pos.Y, candidateCharacter, setupFunc, SpawnCollisionPolicy{})
				if handle != types.InvalidHandle {
					finalize(handle, candidateCharacter)
				}
			}()
		}
		if handle != types.InvalidHandle {
			character, shard = candidateCharacter, targetShard

			spawned = true
			break
		}
		if !pos.Home {
			targetShard.mu.Lock()
			targetShard.UnregisterEntityAOI(playerEntityID)
			targetShard.mu.Unlock()
		}
		var capacityErr *playerSpawnCapacityError
		if errors.As(spawnErr, &capacityErr) {
			g.logger.Error("Player spawn rejected: entity capacity exhausted",
				zap.Uint64("client_id", c.ID),
				zap.Int64("character_id", character.ID),
				zap.Int("active_entities", capacityErr.active),
				zap.Int("entity_capacity", capacityErr.capacity),
				zap.Error(spawnErr),
			)
			c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Spawn failed: server entity capacity exhausted")
			return
		}

		if spawnErr != nil {
			g.logger.Error("Player spawn rejected: setup failed",
				zap.Uint64("client_id", c.ID),
				zap.Int64("character_id", character.ID),
				zap.Error(spawnErr),
			)
			c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Spawn failed: player setup error")
			return
		}

		g.logger.Debug("failed to spawn player", zap.Int64("character_id", character.ID), zap.Any("coord", pos))
	}

	if !spawned {
		g.logger.Debug("Player NOT spawned", zap.Int64("character_id", character.ID))
		c.SendError(netproto.ErrorCode_ERROR_CODE_PATH_BLOCKED, "Spawn failed: no valid position")
		return
	}
	if sourceShard != shard {
		// Ordinary character snapshots do not save Layer. Persist a successful
		// cross-layer fallback even when its socket closes during finalization.
		persistCtx, persistCancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := g.db.Queries().UpdateCharacterPositionAndLayer(persistCtx, repository.UpdateCharacterPositionAndLayerParams{
			ID: character.ID, X: character.X, Y: character.Y, Layer: character.Layer,
		})
		persistCancel()
		if err != nil {
			g.logger.Warn("Login fallback: failed to persist final position/layer",
				zap.Int64("character_id", character.ID),
				zap.Int("target_layer", character.Layer),
				zap.Int("target_x", character.X),
				zap.Int("target_y", character.Y),
				zap.Error(err),
			)
		}
	}

	if !attached {
		return
	}

	g.logger.Info("Player spawned",
		zap.Uint64("client_id", c.ID),
		zap.Int64("character_id", character.ID),
		zap.Uint64("entity_id", uint64(playerEntityID)),
		zap.Any("posX", character.X),
		zap.Any("posY", character.Y),
	)
}

// A canceled cross-layer spawn can retain its old-layer cache until a later
// login attaches on the now-persisted destination layer. The live body then
// supersedes every offline snapshot. Retire them before releasing its lock,
// so a subsequent disconnect/expiry cannot publish a newer snapshot first.
func (g *Game) retireLoginRuntimeState(attached *Shard, playerEntityID types.EntityID) {
	attached.offlineHealth.Delete(playerEntityID)
	if g.shardManager != nil {
		for _, shard := range g.shardManager.GetShards() {
			if shard != attached {
				shard.offlineHealth.Delete(playerEntityID)
			}
		}
	}
}

func (g *Game) loadPlayerHearth(character types.EntityID) error {
	surface := g.shardManager.GetShard(hearth.SurfaceLayer)
	if surface == nil {
		return fmt.Errorf("hearth surface shard is unavailable")
	}
	surface.mu.Lock()
	defer surface.mu.Unlock()

	runtime, ok := ecs.TryGetResource[hearth.Runtime](surface.world)
	if !ok || runtime.Index == nil {
		return fmt.Errorf("hearth runtime is unavailable")
	}
	defs := objectdefs.Global()
	if defs == nil {
		return fmt.Errorf("hearth definitions are unavailable")
	}
	def, ok := defs.GetByKey("hearth_fire")
	if !ok || def == nil {
		return fmt.Errorf("hearth definition is unavailable")
	}
	if err := runtime.LoadHome(character, def.DefID); err != nil {
		return err
	}
	if runtime.Index.Snapshot(character).State == hearth.Unknown {
		return hearth.ErrUnknownHome
	}
	return nil
}

func headingDegreesToRadians(heading int16) float64 {
	degrees := math.Mod(float64(heading), 360)
	if degrees < 0 {
		degrees += 360
	}
	return degrees * math.Pi / 180
}

func loadCharacterProfileData(character repository.Character, logger *zap.Logger) (components.CharacterExperience, []string, []string) {
	experience, err := components.UnmarshalCharacterExperience(character.Exp)
	if err != nil {
		logger.Warn("Failed to parse character experience, using defaults",
			zap.Int64("character_id", character.ID),
			zap.Error(err))
		experience = components.CharacterExperience{}
	}

	skills, err := components.UnmarshalStringSet(character.Skills)
	if err != nil {
		logger.Warn("Failed to parse character skills, using defaults",
			zap.Int64("character_id", character.ID),
			zap.Error(err))
		skills = []string{}
	}

	discovery, err := components.UnmarshalStringSet(character.Discovery)
	if err != nil {
		logger.Warn("Failed to parse character discovery, using defaults",
			zap.Int64("character_id", character.ID),
			zap.Error(err))
		discovery = []string{}
	}

	return experience, skills, discovery
}

func (g *Game) buildPlayerSetupFunc(
	ctx context.Context,
	character repository.Character,
	pos spawnPos,
	normalizedAttributes characterattrs.Values,
	profileExperience components.CharacterExperience,
	profileSkills []string,
	profileDiscovery []string,
	runtimeHealth ...components.EntityHealth,
) func(*ecs.World, types.Handle) error {
	var runtime *playerRuntimeState
	if len(runtimeHealth) > 0 {
		runtime = &playerRuntimeState{Health: runtimeHealth[0]}
	}
	return g.buildPlayerSetupWithRuntimeFunc(ctx, character, pos, normalizedAttributes, profileExperience, profileSkills, profileDiscovery, runtime)
}

func (g *Game) buildPlayerSetupWithRuntimeFunc(
	ctx context.Context,
	character repository.Character,
	pos spawnPos,
	normalizedAttributes characterattrs.Values,
	profileExperience components.CharacterExperience,
	profileSkills []string,
	profileDiscovery []string,
	runtime *playerRuntimeState,
) func(*ecs.World, types.Handle) error {
	return func(w *ecs.World, h types.Handle) error {
		cooldowns, err := loadCharacterActionCooldowns(character.ActionCooldowns, ecs.GetResource[ecs.TimeState](w).UnixMs)
		if err != nil {
			return fmt.Errorf("character %d: %w", character.ID, err)
		}
		ecs.AddComponent(w, h, cooldowns)
		playerDef, _ := objectdefs.Global().GetByKey("player")
		var playerTypeID uint32
		var playerBehaviors []string
		if playerDef != nil {
			playerTypeID = uint32(playerDef.DefID)
			playerBehaviors = playerDef.CopyBehaviorOrder()
		}
		ecs.AddComponent(w, h, components.EntityInfo{
			TypeID:    playerTypeID,
			Behaviors: playerBehaviors,
			IsStatic:  false,
			Region:    character.Region,
			Layer:     character.Layer,
		})
		ecs.AddComponent(w, h, components.Transform{
			X:         float64(pos.X),
			Y:         float64(pos.Y),
			Direction: headingDegreesToRadians(character.Heading),
		})
		ecs.AddComponent(w, h, components.ChunkRef{
			CurrentChunkX: pos.X / _const.ChunkWorldSize,
			CurrentChunkY: pos.Y / _const.ChunkWorldSize,
			PrevChunkX:    pos.X / _const.ChunkWorldSize,
			PrevChunkY:    pos.Y / _const.ChunkWorldSize,
		})
		ecs.AddComponent(w, h, components.Movement{
			VelocityX:        0,
			VelocityY:        0,
			Mode:             _const.Walk,
			State:            _const.StateIdle,
			Speed:            _const.PlayerSpeed,
			TargetType:       _const.TargetNone,
			TargetX:          0,
			TargetY:          0,
			TargetHandle:     types.InvalidHandle,
			InteractionRange: 5.0,
		})
		ecs.AddComponent(w, h, components.Collider{
			HalfWidth:  _const.PlayerColliderSize / 2,
			HalfHeight: _const.PlayerColliderSize / 2,
			Layer:      _const.PlayerLayer,
			Mask:       _const.PlayerMask,
		})
		ecs.AddComponent(w, h, components.CollisionResult{
			HasCollision: false,
		})
		ecs.AddComponent(w, h, components.Appearance{
			Name:     &character.Name,
			Resource: "player",
		})
		ecs.AddComponent(w, h, components.Vision{
			Radius: _const.PlayerVisionRadius,
			Power:  _const.PlayerVisionPower,
		})
		ecs.AddComponent(w, h, components.CharacterProfile{
			Attributes: characterattrs.Clone(normalizedAttributes),
			Experience: components.CharacterExperience{
				LP:       profileExperience.LP,
				Nature:   profileExperience.Nature,
				Industry: profileExperience.Industry,
				Combat:   profileExperience.Combat,
			},
			Skills:    append([]string(nil), profileSkills...),
			Discovery: append([]string(nil), profileDiscovery...),
		})
		initialStats := buildInitialEntityStats(character.Stamina, character.Energy, normalizedAttributes)
		ecs.AddComponent(w, h, initialStats)
		state, err := g.resolveLoginRuntimeState(w, character, normalizedAttributes, runtime)
		if err != nil {
			return fmt.Errorf("load character health: %w", err)
		}
		ecs.AddComponent(w, h, state.Health)
		ecs.UpdateEntityStatsRegenSchedule(
			w,
			h,
			initialStats.Stamina,
			initialStats.Energy,
			entitystats.MaxStaminaFromAttributes(normalizedAttributes),
		)

		var inventories []inventory.InventoryDataV1
		if runtime != nil && runtime.transfer != nil {
			inventories = runtime.transfer.inventories
		} else {
			inventories, err = g.readPlayerInventories(ctx, character.ID)
			if err != nil {
				return err
			}
		}
		// Load inventories into ECS
		loadResult, err := g.inventoryLoader.LoadPlayerInventories(w, types.EntityID(character.ID), inventories)
		if err != nil {
			return fmt.Errorf("load player inventories: %w", err)
		} else {
			if len(loadResult.Warnings) > 0 {
				g.logger.Warn("Inventory load warnings",
					zap.Int64("character_id", character.ID),
					zap.Strings("warnings", loadResult.Warnings))
			}

			// Create InventoryOwner component with all inventory links (including nested)
			inventoryLinks := make([]components.InventoryLink, 0, len(loadResult.ContainerHandles))
			refIndex := ecs.GetResource[ecs.InventoryRefIndex](w)
			for _, containerHandle := range loadResult.ContainerHandles {
				if !w.Alive(containerHandle) {
					continue
				}
				container, hasContainer := ecs.GetComponent[components.InventoryContainer](w, containerHandle)
				if hasContainer {
					inventoryLinks = append(inventoryLinks, components.InventoryLink{
						Kind:    container.Kind,
						Key:     container.Key,
						OwnerID: container.OwnerID,
						Handle:  containerHandle,
					})
					refIndex.Add(container.Kind, container.OwnerID, container.Key, containerHandle)
				}
			}
			ecs.AddComponent(w, h, components.InventoryOwner{
				Inventories: inventoryLinks,
			})

			g.logger.Debug("Player inventories loaded",
				zap.Int64("character_id", character.ID),
				zap.Int("containers", len(loadResult.ContainerHandles)),
				zap.Bool("lost_and_found_used", loadResult.LostAndFoundUsed))
		}
		if err := restorePlayerCombatState(w, h, types.EntityID(character.ID), state.CombatState); err != nil {
			return fmt.Errorf("load character combat state: %w", err)
		}
		return nil
	}
}

func (g *Game) readPlayerInventories(ctx context.Context, id int64) ([]inventory.InventoryDataV1, error) {
	rows, err := g.db.Queries().GetInventoriesByOwner(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("load player inventories from database: %w", err)
	}
	inventories, warnings := g.inventoryLoader.ParseInventoriesFromDB(rows)
	if len(warnings) > 0 {
		g.logger.Warn("Inventory parse warnings", zap.Int64("character_id", id), zap.Strings("warnings", warnings))
	}
	return g.enrichWithMissingDefaults(inventories), nil
}

func buildInitialEntityStats(
	rawStamina float64,
	rawEnergy float64,
	attributes characterattrs.Values,
) components.EntityStats {
	maxStamina := entitystats.MaxStaminaFromAttributes(attributes)
	initialStamina := entitystats.ClampStamina(rawStamina, maxStamina)
	initialEnergy := rawEnergy
	if initialEnergy < 0 {
		initialEnergy = 0
	}
	return components.EntityStats{
		Stamina: initialStamina,
		Energy:  initialEnergy,
	}
}

// Runtime values take precedence over the database row, including when a
// failed spawn retries later. The registry entry is retired only at attachment.
func (g *Game) resolveLoginHealth(w *ecs.World, character repository.Character, attributes characterattrs.Values, runtimeHealth []components.EntityHealth) (components.EntityHealth, error) {
	var runtime *playerRuntimeState
	if len(runtimeHealth) > 0 {
		runtime = &playerRuntimeState{Health: runtimeHealth[0]}
	}
	state, err := g.resolveLoginRuntimeState(w, character, attributes, runtime)
	return state.Health, err
}

func (g *Game) resolveLoginRuntimeState(w *ecs.World, character repository.Character, attributes characterattrs.Values, runtime *playerRuntimeState) (playerRuntimeState, error) {
	state := playerRuntimeState{Health: components.EntityHealth{SHP: character.Shp, HHP: character.Hhp, IsLying: character.IsLying}}
	if runtime != nil {
		state = *runtime
	} else if g.shardManager != nil {
		if shard := g.shardManager.GetShard(character.Layer); shard != nil {
			if cached, exists := shard.offlineHealth.Load(types.EntityID(character.ID)); exists {
				var valid bool
				state, valid = cached.(playerRuntimeState)
				if !valid {
					return playerRuntimeState{}, ErrInvalidPlayerRuntimeState
				}
			}
		}
	}
	initial, err := buildInitialEntityHealth(state.Health.SHP, state.Health.HHP, attributes, g.cfg.Game.LifeDeathFactor)
	if err != nil {
		return playerRuntimeState{}, err
	}
	if err := ecs.ValidateCombatState(state.CombatState); err != nil {
		return playerRuntimeState{}, err
	}
	state.Health.SHP, state.Health.HHP = initial.SHP, initial.HHP
	playerstate.ResolveKnockout(&state.Health, ecs.GetResource[ecs.TimeState](w).UnixMs)
	return state, nil
}

func buildInitialEntityHealth(
	rawSHP float64,
	rawHHP float64,
	attributes characterattrs.Values,
	lifeDeathFactor float64,
) (components.EntityHealth, error) {
	if err := entityhealth.ValidatePools(rawSHP, rawHHP); err != nil {
		return components.EntityHealth{}, err
	}
	mhp := entityhealth.MaxHHPFromCon(characterattrs.Get(attributes, characterattrs.CON), lifeDeathFactor)
	shp, hhp := entityhealth.ClampHealth(rawSHP, rawHHP, mhp)
	return components.EntityHealth{
		SHP: shp,
		HHP: hhp,
	}, nil
}

// tryReattachPlayer attempts to reattach a client to an existing detached entity
// Returns true if reattach was successful, false if normal spawn should proceed
func (g *Game) tryReattachPlayer(c *network.Client, shard *Shard, playerEntityID types.EntityID, character repository.Character) bool {
	shard.mu.Lock()
	defer shard.unlockAndCompletePermanentDeaths()

	detachedEntities := ecs.GetResource[ecs.DetachedEntities](shard.world)

	// Check if entity is detached
	detachedEntity, isDetached := detachedEntities.GetDetachedEntity(playerEntityID)
	if !isDetached {
		return false
	}

	handle := detachedEntity.Handle

	// Verify entity is still alive
	if !shard.world.Alive(handle) {
		// Entity was despawned (e.g., killed), remove from detached map and proceed with normal spawn
		detachedEntities.RemoveDetachedEntity(playerEntityID)
		g.logger.Info("Detached entity no longer alive, proceeding with normal spawn",
			zap.Uint64("client_id", c.ID),
			zap.Int64("character_id", int64(playerEntityID)),
		)
		return false
	}

	if !ecs.HasComponent[components.ActionCooldowns](shard.world, handle) {
		cooldowns, err := loadCharacterActionCooldowns(character.ActionCooldowns, ecs.GetResource[ecs.TimeState](shard.world).UnixMs)
		if err != nil {
			g.logger.Error("Failed to restore action cooldowns", zap.Int64("character_id", character.ID), zap.Error(err))
			c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Failed to restore action cooldowns")
			return true
		}
		ecs.AddComponent(shard.world, handle, cooldowns)
	}

	// Remove from detached map (cancel expiration timer)
	if err := shard.prepareCreatureCombatTarget(handle); err != nil {
		g.logger.Error("Failed to prepare reattached combat target", zap.Error(err))
		c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Failed to restore character health")
		return true
	}
	if shard.playerLogout != nil {
		if err := shard.playerLogout.PreparePlayer(handle); err != nil {
			g.logger.Error("Failed to prepare reattached logout state", zap.Error(err))
			c.SendError(netproto.ErrorCode_ERROR_CODE_INTERNAL_ERROR, "Failed to restore character state")
			return true
		}
	}

	// Re-register character entity for periodic saving
	charEntities := ecs.GetResource[ecs.CharacterEntities](shard.world)
	nextSaveAt := g.clock.GameNow().Add(g.cfg.Game.PlayerSaveInterval)
	charEntities.Add(playerEntityID, handle, nextSaveAt)

	profile, hasProfile := ecs.GetComponent[components.CharacterProfile](shard.world, handle)
	var normalizedAttributes characterattrs.Values
	if !hasProfile {
		profileExperience, profileSkills, profileDiscovery := loadCharacterProfileData(character, g.logger)
		normalizedAttributes, _ = characterattrs.FromRaw(character.Attributes)
		ecs.AddComponent(shard.world, handle, components.CharacterProfile{
			Attributes: normalizedAttributes,
			Experience: components.CharacterExperience{
				LP:       profileExperience.LP,
				Nature:   profileExperience.Nature,
				Industry: profileExperience.Industry,
				Combat:   profileExperience.Combat,
			},
			Skills:    profileSkills,
			Discovery: profileDiscovery,
		})
	} else {
		normalizedAttributes = characterattrs.Normalize(profile.Attributes)
	}
	if _, hasStats := ecs.GetComponent[components.EntityStats](shard.world, handle); !hasStats {
		initialStats := buildInitialEntityStats(character.Stamina, character.Energy, normalizedAttributes)
		ecs.AddComponent(shard.world, handle, initialStats)
	}
	if stats, hasStats := ecs.GetComponent[components.EntityStats](shard.world, handle); hasStats {
		ecs.UpdateEntityStatsRegenSchedule(
			shard.world,
			handle,
			stats.Stamina,
			stats.Energy,
			entitystats.MaxStaminaFromAttributes(normalizedAttributes),
		)
	}

	detachedDuration := ecs.GetResource[ecs.TimeState](shard.world).Now.Sub(detachedEntity.DetachedAt)

	// Get current position from entity
	var posX, posY int
	if transform, hasTransform := ecs.GetComponent[components.Transform](shard.world, handle); hasTransform {
		posX = int(transform.X)
		posY = int(transform.Y)
	}
	character.Layer, character.X, character.Y = shard.layer, posX, posY

	if !g.attachClientToWorldLocked(shard, c, playerEntityID, character, handle) {
		return true
	}
	detachedEntities.RemoveDetachedEntity(playerEntityID)

	// Force immediate visibility update for the reattached observer
	g.ensureObserverVisibilityImmediate(shard.world, handle)
	visState := ecs.GetResource[ecs.VisibilityState](shard.world)
	if observerVis, ok := visState.VisibleByObserver[handle]; ok {
		// Send spawn events for all currently visible entities
		g.logger.Debug("Sending spawn events for reattached player's visible entities",
			zap.Uint64("client_id", c.ID),
			zap.Int64("character_id", int64(playerEntityID)),
			zap.Int("visible_count", len(observerVis.Known)),
		)

		publishReattachSpawns(shard, playerEntityID, observerVis.Known)
	}

	g.logger.Info("Player reattached to existing entity",
		zap.Uint64("client_id", c.ID),
		zap.Int64("character_id", int64(playerEntityID)),
		zap.Int("layer", character.Layer),
		zap.Duration("detached_duration", detachedDuration),
		zap.Int("pos_x", posX),
		zap.Int("pos_y", posY),
	)

	return true
}

func publishReattachSpawns(shard *Shard, observerID types.EntityID, known map[types.Handle]types.EntityID) {
	entries := make([]ecs.SpawnBatchEntry, 0, len(known))
	for targetHandle, targetID := range known {
		if shard.world.Alive(targetHandle) {
			entries = append(entries, ecs.SpawnBatchEntry{EntityID: targetID, Handle: targetHandle})
		}
	}
	if len(entries) > 0 {
		shard.PublishEventAsync(
			ecs.NewEntitySpawnBatchEvent(observerID, entries, shard.world.Layer),
			eventbus.PriorityMedium,
		)
	}
}

func (g *Game) isValidSpawnPos(x, y int) bool {
	chunkSize := _const.ChunkSize * _const.CoordPerTile
	marginPixels := g.cfg.Game.WorldMarginTiles * _const.CoordPerTile
	minX := g.cfg.Game.WorldMinXChunks*chunkSize + marginPixels
	maxX := (g.cfg.Game.WorldMinXChunks+g.cfg.Game.WorldWidthChunks)*chunkSize - marginPixels
	minY := g.cfg.Game.WorldMinYChunks*chunkSize + marginPixels
	maxY := (g.cfg.Game.WorldMinYChunks+g.cfg.Game.WorldHeightChunks)*chunkSize - marginPixels

	return x >= minX && x < maxX && y >= minY && y < maxY
}

func (g *Game) generateLoginSpawnCandidates(character repository.Character) []loginSpawnCandidate {
	ordinary := g.generateSpawnCandidates(character.X, character.Y)
	candidates := make([]loginSpawnCandidate, 0, len(ordinary)+1)
	if len(ordinary) > 0 && ordinary[0] == (spawnPos{X: character.X, Y: character.Y}) {
		candidates = append(candidates, loginSpawnCandidate{spawnPos: ordinary[0], Layer: character.Layer})
		ordinary = ordinary[1:]
	}
	if surface := g.shardManager.GetShard(hearth.SurfaceLayer); surface != nil {
		surface.mu.Lock()
		if runtime, exists := ecs.TryGetResource[hearth.Runtime](surface.world); exists && runtime.Index != nil {
			if snapshot := runtime.Index.Snapshot(types.EntityID(character.ID)); snapshot.CanReturn() {
				candidates = append(candidates, loginSpawnCandidate{
					spawnPos: spawnPos{X: snapshot.Home.X, Y: snapshot.Home.Y}, Layer: hearth.SurfaceLayer, Home: true,
				})
			}
		}
		surface.mu.Unlock()
	}
	for _, pos := range ordinary {
		candidates = append(candidates, loginSpawnCandidate{spawnPos: pos, Layer: character.Layer})
	}
	return candidates
}

func (g *Game) generateSpawnCandidates(dbX, dbY int) []spawnPos {
	candidates := make([]spawnPos, 0, 1+g.cfg.Game.NearSpawnTries+g.cfg.Game.RandomSpawnTries)

	if g.isValidSpawnPos(dbX, dbY) {
		candidates = append(candidates, spawnPos{X: dbX, Y: dbY})
	}

	radius := g.cfg.Game.NearSpawnRadius
	visited := make(map[spawnPos]struct{})
	visited[spawnPos{X: dbX, Y: dbY}] = struct{}{}

	for i := 0; i < g.cfg.Game.NearSpawnTries; i++ {
		dx := rand.Intn(radius*2+1) - radius
		dy := rand.Intn(radius*2+1) - radius
		pos := spawnPos{X: dbX + dx, Y: dbY + dy}
		if _, exists := visited[pos]; !exists {
			visited[pos] = struct{}{}
			if g.isValidSpawnPos(pos.X, pos.Y) {
				candidates = append(candidates, pos)
			}
		}
	}

	chunkSize := _const.ChunkSize * _const.CoordPerTile
	marginPixels := g.cfg.Game.WorldMarginTiles * _const.CoordPerTile
	for i := 0; i < g.cfg.Game.RandomSpawnTries; i++ {
		minX := g.cfg.Game.WorldMinXChunks*chunkSize + marginPixels
		maxX := (g.cfg.Game.WorldMinXChunks+g.cfg.Game.WorldWidthChunks)*chunkSize - marginPixels
		minY := g.cfg.Game.WorldMinYChunks*chunkSize + marginPixels
		maxY := (g.cfg.Game.WorldMinYChunks+g.cfg.Game.WorldHeightChunks)*chunkSize - marginPixels

		if maxX <= minX || maxY <= minY {
			break
		}

		pos := spawnPos{
			X: minX + rand.Intn(maxX-minX),
			Y: minY + rand.Intn(maxY-minY),
		}
		if g.isValidSpawnPos(pos.X, pos.Y) {
			candidates = append(candidates, pos)
		}
	}

	return candidates
}

func (g *Game) sendPlayerEnterWorld(c *network.Client, entityID types.EntityID, shard *Shard, character repository.Character) {

	select {
	case <-c.Done():
		return
	default:
	}

	hearing := g.cfg.Game.Audio.BaseHearing
	freshnessMs := g.cfg.Game.Audio.FreshnessMs
	if shard != nil && shard.soundEvents != nil {
		hearing = shard.soundEvents.EffectiveHearing(shard.world.GetHandleByEntityID(entityID))
		freshnessMs = shard.soundEvents.config.FreshnessMs
	}
	// Send enter world after chunks are sent (signals "ready to render")
	enterWorld := &netproto.ServerMessage{
		Payload: &netproto.ServerMessage_PlayerEnterWorld{
			PlayerEnterWorld: &netproto.S2C_PlayerEnterWorld{
				EntityId:    uint64(entityID),
				Name:        character.Name,
				StreamEpoch: c.StreamEpoch.Load(),
				Audio: &netproto.S2C_AudioParameters{
					Hearing:     hearing,
					FreshnessMs: uint32(freshnessMs),
				},
			},
		},
	}

	data, err := proto.Marshal(enterWorld)
	if err != nil {
		g.logger.Error("Failed to marshal player enter world", zap.Uint64("client_id", c.ID), zap.Error(err))
		return
	}
	c.Send(data)
}

func (g *Game) attachClientToWorld(
	shard *Shard,
	client *network.Client,
	playerEntityID types.EntityID,
	character repository.Character,
	handle types.Handle,
) bool {
	if shard == nil || client == nil || handle == types.InvalidHandle {
		return false
	}
	shard.mu.Lock()
	defer shard.unlockAndCompletePermanentDeaths()
	if !g.attachClientToWorldLocked(shard, client, playerEntityID, character, handle) {
		identity, exists := shard.world.GetExternalID(handle)
		if shard.world.Alive(handle) && exists && identity == playerEntityID {
			delay := time.Duration(shard.cfg.Game.DisconnectDelay) * time.Second
			shard.queuePlayerLogoutLocked(playerEntityID, handle, ecs.GetResource[ecs.TimeState](shard.world).Now, delay)
		}
		return false
	}
	g.ensureObserverVisibilityImmediate(shard.world, handle)
	return true
}

// The caller owns the world lock, including reattachment which also mutates
// detached-player state. Listener membership is published in that same section.
func (g *Game) attachClientToWorldLocked(shard *Shard, client *network.Client, playerEntityID types.EntityID, character repository.Character, handle types.Handle) bool {
	if client == nil {
		return false
	}
	identity, exists := shard.world.GetExternalID(handle)
	if !shard.world.Alive(handle) || !exists || identity != playerEntityID {
		return false
	}
	// Publish under the destination lock before checking Done. A disconnect
	// either observes this shard and waits for the bind, or has already closed
	// the socket and the caller schedules logout for the restored body.
	client.SetLayer(shard.layer)
	select {
	case <-client.Done():
		return false
	default:
	}

	ecs.WithComponent(shard.world, handle, func(health *components.EntityHealth) {
		before := health.IsLying
		playerstate.ResolveKnockout(health, ecs.GetResource[ecs.TimeState](shard.world).UnixMs)
		if before != health.IsLying {
			ecs.MarkCharacterVisualDirty(shard.world, playerEntityID)
		}
	})
	shard.PlayerInbox().RemoveClient(client.ID)
	shard.ClientsMu.Lock()
	shard.Clients[playerEntityID] = client

	// Visibility packets use ClientsMu too: publish the new epoch only together
	// with EnterWorld, otherwise an initial spawn can arrive before bootstrap.
	client.ClearDeadObserverMode()
	client.StreamEpoch.Add(1)
	client.InWorld.Store(true)
	g.sendPlayerEnterWorld(client, playerEntityID, shard, character)
	if shard.soundEvents != nil && !shard.soundEvents.Attach(shard.world, handle, client.ID, client.StreamEpoch.Load()) {
		g.logger.Error("Failed to attach world sound listener", zap.Uint64("client_id", client.ID), zap.Uint64("entity_id", uint64(playerEntityID)))
	}
	shard.ClientsMu.Unlock()
	g.retireLoginRuntimeState(shard, playerEntityID)
	shard.ChunkManager().EnableChunkLoadEvents(playerEntityID, client.StreamEpoch.Load())

	if health, exists := ecs.GetComponent[components.EntityHealth](shard.world, handle); exists && health.HHP <= 0 {
		shard.HandlePlayerPermanentDeath(shard.world, playerEntityID, handle)
		return true
	}
	g.enqueuePlayerBootstrapSnapshots(shard, playerEntityID, handle)
	return true
}

func (g *Game) enqueuePlayerBootstrapSnapshots(shard *Shard, playerEntityID types.EntityID, handle types.Handle) {
	if shard == nil || handle == types.InvalidHandle {
		return
	}

	_ = shard.ServerInbox().Enqueue(&network.ServerJob{
		JobType:  network.JobSendActionSnapshot,
		TargetID: playerEntityID,
		Payload:  &network.ActionSnapshotJobPayload{Handle: handle},
	})
	_ = shard.ServerInbox().Enqueue(&network.ServerJob{
		JobType:  network.JobSendInventorySnapshot,
		TargetID: playerEntityID,
		Payload:  &network.InventorySnapshotJobPayload{Handle: handle},
	})
	_ = shard.ServerInbox().Enqueue(&network.ServerJob{
		JobType:  network.JobSendCharacterProfileSnapshot,
		TargetID: playerEntityID,
		Payload:  &network.CharacterProfileSnapshotJobPayload{Handle: handle},
	})
	_ = shard.ServerInbox().Enqueue(&network.ServerJob{
		JobType:  network.JobSendPlayerStatsSnapshot,
		TargetID: playerEntityID,
		Payload:  &network.PlayerStatsSnapshotJobPayload{Handle: handle},
	})
	_ = shard.ServerInbox().Enqueue(&network.ServerJob{
		JobType:  network.JobSendMovementModeSnapshot,
		TargetID: playerEntityID,
		Payload:  &network.MovementModeSnapshotJobPayload{Handle: handle},
	})
	_ = shard.ServerInbox().Enqueue(&network.ServerJob{
		JobType:  network.JobSendCraftListSnapshot,
		TargetID: playerEntityID,
		Payload:  &network.CraftListSnapshotJobPayload{Handle: handle},
	})
	_ = shard.ServerInbox().Enqueue(&network.ServerJob{
		JobType:  network.JobSendBuildListSnapshot,
		TargetID: playerEntityID,
		Payload:  &network.BuildListSnapshotJobPayload{Handle: handle},
	})

}

func (g *Game) ensureObserverVisibilityImmediate(w *ecs.World, observerHandle types.Handle) {
	if w == nil || observerHandle == types.InvalidHandle || !w.Alive(observerHandle) {
		return
	}
	visState := ecs.GetResource[ecs.VisibilityState](w)
	visState.Mu.Lock()
	observer := visState.VisibleByObserver[observerHandle]
	if observer.Known == nil {
		observer.Known = make(map[types.Handle]types.EntityID, 32)
	}
	observer.NextUpdateTime = time.Time{}
	visState.VisibleByObserver[observerHandle] = observer
	visState.Mu.Unlock()
}

// enrichWithMissingDefaults enriches database inventories with missing default inventories by kind+key
func (g *Game) enrichWithMissingDefaults(dbInventories []inventory.InventoryDataV1) []inventory.InventoryDataV1 {
	// Create map of existing inventories by kind+key for quick lookup
	existing := make(map[string]bool)
	for _, inv := range dbInventories {
		key := fmt.Sprintf("%d_%d", inv.Kind, inv.Key)
		existing[key] = true
	}

	result := make([]inventory.InventoryDataV1, len(dbInventories))
	copy(result, dbInventories)

	// Define required default inventories by kind+key
	defaultInventories := []inventory.InventoryDataV1{
		{
			Kind:    uint8(_const.InventoryGrid),
			Key:     0, // Default key for Grid inventory
			Width:   inventory.DefaultBackpackWidth,
			Height:  inventory.DefaultBackpackHeight,
			Version: 1,
			Items:   []inventory.InventoryItemV1{}, // Empty inventory
		},
		{
			Kind:    uint8(_const.InventoryEquipment),
			Key:     0, // Default key for Equipment inventory
			Version: 1,
			Items:   []inventory.InventoryItemV1{}, // Empty inventory
		},
		{
			Kind:    uint8(_const.InventoryHand),
			Key:     0,
			Version: 1,
			Items:   []inventory.InventoryItemV1{},
		},
	}

	// Add missing default inventories
	for _, defaultInv := range defaultInventories {
		key := fmt.Sprintf("%d_%d", defaultInv.Kind, defaultInv.Key)
		if !existing[key] {
			g.logger.Debug("Adding missing default inventory",
				zap.Uint8("kind", defaultInv.Kind),
				zap.Uint32("key", defaultInv.Key))
			result = append(result, defaultInv)
		}
	}

	return result
}
