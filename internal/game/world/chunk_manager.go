package world

import (
	"context"
	"errors"
	"fmt"

	_const "origin/internal/const"
	"origin/internal/core"
	"origin/internal/ecs/components"
	"origin/internal/types"
	"sync"
	"sync/atomic"
	"time"

	"origin/internal/config"
	"origin/internal/ecs"
	ecssystems "origin/internal/ecs/systems"
	"origin/internal/eventbus"
	"origin/internal/game/behaviors/contracts"
	"origin/internal/game/lifecycle"
	"origin/internal/mathutil"
	"origin/internal/persistence"
	"origin/internal/persistence/repository"

	lru "github.com/hashicorp/golang-lru/v2/expirable"
	"go.uber.org/zap"
)

// Ensure context is used (for eventbus handler signature)
var _ context.Context

type loadRequest struct {
	coord types.ChunkCoord
	done  chan struct{}
	err   error
}

type saveRequest struct {
	coord types.ChunkCoord
	chunk *core.Chunk
	job   PersistenceJob
}

type saveRetry struct {
	chunk *core.Chunk
	due   time.Time
}

const (
	chunkSaveRetryDelay           = time.Second
	activationCapacityLogInterval = 5 * time.Second
)

type ChunkStats struct {
	ActiveCount      int64
	PreloadedCount   int64
	InactiveCount    int64
	LoadRequests     int64
	LoadBackpressure int64
	PendingLoads     int64
	SaveRequests     int64
	CacheHits        int64
	CacheMisses      int64
}

// EntityAOI represents Area of Interest for a single entity
type EntityAOI struct {
	EntityID            types.EntityID
	CenterChunk         types.ChunkCoord
	ActiveChunks        map[types.ChunkCoord]struct{}
	PreloadChunks       map[types.ChunkCoord]struct{}
	SendChunkLoadEvents bool
	StreamEpoch         uint32
	NextChunkEventSeq   uint64
}

func newEntityAOI(entityID types.EntityID, center types.ChunkCoord, sendChunkLoadEvents bool) *EntityAOI {
	return &EntityAOI{
		EntityID:            entityID,
		CenterChunk:         center,
		ActiveChunks:        make(map[types.ChunkCoord]struct{}),
		PreloadChunks:       make(map[types.ChunkCoord]struct{}),
		SendChunkLoadEvents: sendChunkLoadEvents,
	}
}

// ChunkInterest tracks which entities are interested in a chunk
type ChunkInterest struct {
	activeEntities  map[types.EntityID]struct{} // entities with this chunk in active zone
	preloadEntities map[types.EntityID]struct{} // entities with this chunk in preload zone (not active)
}

func newChunkInterest() *ChunkInterest {
	return &ChunkInterest{
		activeEntities:  make(map[types.EntityID]struct{}),
		preloadEntities: make(map[types.EntityID]struct{}),
	}
}

func (ci *ChunkInterest) isEmpty() bool {
	return len(ci.activeEntities) == 0 && len(ci.preloadEntities) == 0
}

func (ci *ChunkInterest) hasActive() bool {
	return len(ci.activeEntities) > 0
}

func (ci *ChunkInterest) hasPreload() bool {
	return len(ci.preloadEntities) > 0
}

var (
	ErrChunkNotLoaded = errors.New("chunk not loaded")
)

type ChunkManager struct {
	positionObserver  core.PositionObserver
	cfg               *config.Config
	db                *persistence.Postgres
	world             *ecs.World
	shard             interface{}
	layer             int
	region            int
	objectFactory     *ObjectFactory
	behaviorRegistry  contracts.BehaviorRegistry
	restoreReconciler contracts.RestoredObjectReconciler
	logger            *zap.Logger

	activationPreparer func(*core.Chunk, []*repository.Object) error

	// Activation runs under streamMu; rate-limit capacity warnings across chunks.
	lastActivationCapacityWarning time.Time
	remainingDroppedActivations   int
	dropExpiry                    *chunkDropExpiryCoordinator

	// Serializes AOI transitions, tile mutations, and snapshot/event creation,
	// including initial enabling outside the shard tick. Optional activation
	// preparation may perform synchronous I/O under the owning shard, stream and
	// chunk persistence locks.
	streamMu    sync.Mutex
	readyMu     sync.Mutex
	readyChunks map[types.ChunkCoord]struct{}
	// Protected by readyMu so Update can detect due retries without touching ECS off-thread.
	activationRetries   map[types.ChunkCoord]activationRetry
	deactivationRetries map[types.ChunkCoord]deactivationRetry
	retryMu             sync.Mutex
	saveRetries         map[types.ChunkCoord]saveRetry

	chunks        map[types.ChunkCoord]*core.Chunk
	chunksMu      sync.RWMutex
	persistenceMu sync.Mutex
	persistence   map[types.ChunkCoord]*chunkPersistence

	lruCache *lru.LRU[types.ChunkCoord, *core.Chunk]

	loadQueue    chan *loadRequest
	loadMu       sync.Mutex
	loadRequests map[types.ChunkCoord]*loadRequest
	pendingLoads []*loadRequest
	saveQueue    chan saveRequest
	stopCh       chan struct{}
	wg           sync.WaitGroup
	stopped      int32 // atomic flag to prevent saves after shutdown

	// Per-entity AOI tracking
	entityAOIs map[types.EntityID]*EntityAOI
	aoiMu      sync.RWMutex

	// Global chunk interest tracking
	chunkInterests map[types.ChunkCoord]*ChunkInterest
	interestMu     sync.RWMutex

	// Cached active chunks for fast access (hot path optimization)
	activeChunks   map[types.ChunkCoord]struct{}
	activeChunksMu sync.RWMutex

	stats ChunkStats

	eventBus *eventbus.EventBus
}

// SetRestoredObjectReconciler installs a hook that can hide or replace a
// restored object before it is added to the active chunk's spatial index.
func (cm *ChunkManager) SetRestoredObjectReconciler(reconciler contracts.RestoredObjectReconciler) {
	if cm == nil {
		return
	}
	cm.restoreReconciler = reconciler
}

// SetActivationPreparer installs an optional hook before any raw objects are
// built or exposed. Configure it before activation starts. The callback runs
// with the owning shard, stream and chunk persistence locks held. The slice
// is the current visit window. Do not retain it or inspect the unvisited tail.
func (cm *ChunkManager) SetActivationPreparer(prepare func(*core.Chunk, []*repository.Object) error) {
	if cm == nil {
		return
	}
	cm.activationPreparer = prepare
}

func NewChunkManager(
	cfg *config.Config,
	db *persistence.Postgres,
	world *ecs.World,
	shard interface{},
	layer int,
	region int,
	objectFactory *ObjectFactory,
	behaviorRegistry contracts.BehaviorRegistry,
	eventBus *eventbus.EventBus,
	logger *zap.Logger,
) *ChunkManager {
	ttl := time.Duration(cfg.Game.ChunkLRUTTL) * time.Second

	cm := &ChunkManager{
		cfg:                         cfg,
		db:                          db,
		world:                       world,
		shard:                       shard,
		layer:                       layer,
		region:                      region,
		objectFactory:               objectFactory,
		behaviorRegistry:            behaviorRegistry,
		logger:                      logger.Named("chunk_manager"),
		readyChunks:                 make(map[types.ChunkCoord]struct{}),
		activationRetries:           make(map[types.ChunkCoord]activationRetry),
		deactivationRetries:         make(map[types.ChunkCoord]deactivationRetry),
		saveRetries:                 make(map[types.ChunkCoord]saveRetry),
		chunks:                      make(map[types.ChunkCoord]*core.Chunk),
		persistence:                 make(map[types.ChunkCoord]*chunkPersistence),
		remainingDroppedActivations: committedDroppedActivationBudget,
		loadQueue:                   make(chan *loadRequest, 512),
		loadRequests:                make(map[types.ChunkCoord]*loadRequest),
		saveQueue:                   make(chan saveRequest, 512),
		stopCh:                      make(chan struct{}),
		entityAOIs:                  make(map[types.EntityID]*EntityAOI),
		chunkInterests:              make(map[types.ChunkCoord]*ChunkInterest),
		activeChunks:                make(map[types.ChunkCoord]struct{}),
		eventBus:                    eventBus,
	}
	cm.dropExpiry = newChunkDropExpiryCoordinator(cm)

	cm.lruCache = lru.NewLRU(
		cfg.Game.ChunkLRUCapacity,
		cm.onEvict,
		ttl,
	)

	for i := 0; i < cfg.Game.LoadWorkers; i++ {
		cm.wg.Add(1)
		go cm.loadWorker()
	}

	for i := 0; i < cfg.Game.SaveWorkers; i++ {
		cm.wg.Add(1)
		go cm.saveWorker()
	}
	cm.wg.Add(1)
	go cm.saveRetryWorker()

	return cm
}

// RegisterEntity registers an entity for AOI tracking
func (cm *ChunkManager) RegisterEntity(entityID types.EntityID, worldX, worldY int, sendChunkLoadEvents bool) {
	cm.streamMu.Lock()
	defer cm.streamMu.Unlock()
	center := types.WorldToChunkCoord(worldX, worldY, _const.ChunkSize, _const.CoordPerTile)

	cm.aoiMu.Lock()
	if _, exists := cm.entityAOIs[entityID]; exists {
		cm.aoiMu.Unlock()
		return
	}
	aoi := newEntityAOI(entityID, center, sendChunkLoadEvents)
	cm.entityAOIs[entityID] = aoi
	cm.aoiMu.Unlock()

	cm.updateEntityAOI(entityID, center)
}

// GetEntityEpoch returns the current stream epoch for an entity
func (cm *ChunkManager) GetEntityEpoch(entityID types.EntityID) uint32 {
	cm.aoiMu.RLock()
	defer cm.aoiMu.RUnlock()

	aoi, exists := cm.entityAOIs[entityID]
	if !exists {
		return 0
	}
	return aoi.StreamEpoch
}

// EnableChunkLoadEvents enables chunk load events for an entity
func (cm *ChunkManager) EnableChunkLoadEvents(entityID types.EntityID, epoch uint32) {
	cm.streamMu.Lock()
	defer cm.streamMu.Unlock()
	cm.aoiMu.Lock()
	defer cm.aoiMu.Unlock()

	aoi, exists := cm.entityAOIs[entityID]
	if !exists {
		return
	}

	// Enable chunk events and trigger initial load events
	aoi.SendChunkLoadEvents = true
	if aoi.StreamEpoch != epoch {
		aoi.NextChunkEventSeq = 0
	}
	aoi.StreamEpoch = epoch

	// Get current active chunks and send load events for them
	center := aoi.CenterChunk
	activeRadius := cm.cfg.Game.PlayerActiveChunkRadius

	// Send chunk load events for all currently active chunks
	for dy := -activeRadius; dy <= activeRadius; dy++ {
		for dx := -activeRadius; dx <= activeRadius; dx++ {
			coord := types.ChunkCoord{X: center.X + dx, Y: center.Y + dy}
			if cm.IsWithinWorldBounds(coord) {
				if _, isActive := aoi.ActiveChunks[coord]; isActive {
					cm.publishChunkLoad(aoi, coord)
				}
			}
		}
	}
}

// UnregisterEntity removes an entity from AOI tracking
func (cm *ChunkManager) UnregisterEntity(entityID types.EntityID) {
	cm.UnregisterEntities([]types.EntityID{entityID})
}

// UnregisterEntities removes multiple entities from AOI tracking and
// recalculates chunk states once for the whole batch.
func (cm *ChunkManager) UnregisterEntities(entityIDs []types.EntityID) {
	cm.streamMu.Lock()
	defer cm.streamMu.Unlock()
	if len(entityIDs) == 0 {
		return
	}

	aois := make([]*EntityAOI, 0, len(entityIDs))

	cm.aoiMu.Lock()
	for _, entityID := range entityIDs {
		aoi, exists := cm.entityAOIs[entityID]
		if !exists {
			continue
		}
		delete(cm.entityAOIs, entityID)
		aois = append(aois, aoi)
	}
	cm.aoiMu.Unlock()

	if len(aois) == 0 {
		return
	}

	cm.interestMu.Lock()
	for _, aoi := range aois {
		entityID := aoi.EntityID
		for coord := range aoi.ActiveChunks {
			if interest, exists := cm.chunkInterests[coord]; exists {
				delete(interest.activeEntities, entityID)
			}
		}
		for coord := range aoi.PreloadChunks {
			if interest, exists := cm.chunkInterests[coord]; exists {
				delete(interest.preloadEntities, entityID)
			}
		}
	}
	cm.interestMu.Unlock()

	cm.recalculateChunkStates()
}

// UpdateEntityPosition updates AOI for an entity when it moves to a new chunk
func (cm *ChunkManager) UpdateEntityPosition(entityID types.EntityID, newCenter types.ChunkCoord) {
	cm.streamMu.Lock()
	defer cm.streamMu.Unlock()
	cm.aoiMu.Lock()
	aoi, exists := cm.entityAOIs[entityID]
	if !exists {
		cm.aoiMu.Unlock()
		return
	}
	oldCenter := aoi.CenterChunk
	cm.aoiMu.Unlock()

	if oldCenter == newCenter {
		return
	}

	cm.updateEntityAOI(entityID, newCenter)
}

// updateEntityAOI recalculates AOI zones for a single entity and updates global interests
func (cm *ChunkManager) updateEntityAOI(entityID types.EntityID, newCenter types.ChunkCoord) {
	activeRadius := cm.cfg.Game.PlayerActiveChunkRadius
	preloadRadius := cm.cfg.Game.PlayerPreloadChunkRadius

	newActive := make(map[types.ChunkCoord]struct{})
	newPreload := make(map[types.ChunkCoord]struct{})

	// Calculate new active zone (with bounds checking)
	for dy := -activeRadius; dy <= activeRadius; dy++ {
		for dx := -activeRadius; dx <= activeRadius; dx++ {
			coord := types.ChunkCoord{X: newCenter.X + dx, Y: newCenter.Y + dy}
			if cm.IsWithinWorldBounds(coord) {
				newActive[coord] = struct{}{}
			}
		}
	}

	// Calculate new preload zone (excluding active, with bounds checking)
	for dy := -preloadRadius; dy <= preloadRadius; dy++ {
		for dx := -preloadRadius; dx <= preloadRadius; dx++ {
			coord := types.ChunkCoord{X: newCenter.X + dx, Y: newCenter.Y + dy}
			if cm.IsWithinWorldBounds(coord) {
				if _, isActive := newActive[coord]; !isActive {
					newPreload[coord] = struct{}{}
				}
			}
		}
	}

	cm.aoiMu.Lock()
	aoi, exists := cm.entityAOIs[entityID]
	if !exists {
		cm.aoiMu.Unlock()
		return
	}
	oldActive := aoi.ActiveChunks
	oldPreload := aoi.PreloadChunks
	aoi.CenterChunk = newCenter
	aoi.ActiveChunks = newActive
	aoi.PreloadChunks = newPreload
	sendChunkLoadEvents := aoi.SendChunkLoadEvents // Copy flag while holding lock
	cm.aoiMu.Unlock()

	// Calculate delta for network events
	// toDeactivate = oldActive - newActive (chunks that were active but no longer are)
	// toActivate = newActive - oldActive (chunks that are now active but weren't before)
	toDeactivate := make([]types.ChunkCoord, 0)
	toActivate := make([]types.ChunkCoord, 0)

	for coord := range oldActive {
		if _, stillActive := newActive[coord]; !stillActive {
			toDeactivate = append(toDeactivate, coord)
		}
	}

	for coord := range newActive {
		if _, wasActive := oldActive[coord]; !wasActive {
			toActivate = append(toActivate, coord)
		}
	}

	// Update global chunk interests
	cm.interestMu.Lock()

	// Remove old active interests
	for coord := range oldActive {
		if interest, exists := cm.chunkInterests[coord]; exists {
			delete(interest.activeEntities, entityID)
		}
	}

	// Remove old preload interests
	for coord := range oldPreload {
		if interest, exists := cm.chunkInterests[coord]; exists {
			delete(interest.preloadEntities, entityID)
		}
	}

	// Add new active interests
	for coord := range newActive {
		interest, exists := cm.chunkInterests[coord]
		if !exists {
			interest = newChunkInterest()
			cm.chunkInterests[coord] = interest
		}
		interest.activeEntities[entityID] = struct{}{}
	}

	// Add new preload interests
	for coord := range newPreload {
		interest, exists := cm.chunkInterests[coord]
		if !exists {
			interest = newChunkInterest()
			cm.chunkInterests[coord] = interest
		}
		interest.preloadEntities[entityID] = struct{}{}
	}

	cm.interestMu.Unlock()

	cm.recalculateChunkStates()

	// Publish chunk events for network layer only if enabled
	// Send deactivate first to free client memory, then activate
	if sendChunkLoadEvents {
		for _, coord := range toDeactivate {
			cm.publishChunkUnload(aoi, coord)
		}

		for _, coord := range toActivate {
			cm.publishChunkLoad(aoi, coord)
		}
	}
}

// removeEntityInterests removes all interests for an entity
func (cm *ChunkManager) removeEntityInterests(entityID types.EntityID, aoi *EntityAOI) {
	cm.interestMu.Lock()
	defer cm.interestMu.Unlock()

	for coord := range aoi.ActiveChunks {
		if interest, exists := cm.chunkInterests[coord]; exists {
			delete(interest.activeEntities, entityID)
		}
	}

	for coord := range aoi.PreloadChunks {
		if interest, exists := cm.chunkInterests[coord]; exists {
			delete(interest.preloadEntities, entityID)
		}
	}
}

// chunkInterestSnapshot holds a thread-safe snapshot of interest counts
type chunkInterestSnapshot struct {
	activeCount  int
	preloadCount int
}

// recalculateChunkStates updates chunk states based on global interests
func (cm *ChunkManager) recalculateChunkStates() {
	now := time.Now()
	cm.interestMu.RLock()
	interestsSnapshot := make(map[types.ChunkCoord]chunkInterestSnapshot, len(cm.chunkInterests))
	for coord, interest := range cm.chunkInterests {
		interestsSnapshot[coord] = chunkInterestSnapshot{
			activeCount:  len(interest.activeEntities),
			preloadCount: len(interest.preloadEntities),
		}
	}
	cm.interestMu.RUnlock()

	// Track changes to active chunks
	activatedChunks := make([]types.ChunkCoord, 0)
	deactivatedChunks := make([]types.ChunkCoord, 0)

	for coord, snapshot := range interestsSnapshot {
		chunk := cm.GetChunkFast(coord)
		if cm.persistenceFor(coord).pins.Load() > 0 && snapshot.activeCount == 0 {
			continue
		}
		if chunk == nil || chunk.GetState() != types.ChunkStateActive || snapshot.activeCount == 0 || len(chunk.GetRawObjects()) == 0 {
			cm.clearActivationRetry(coord)
		}
		if chunk == nil || chunk.GetState() != types.ChunkStateActive || snapshot.activeCount > 0 {
			cm.clearDeactivationRetry(coord)
		}

		if snapshot.activeCount > 0 {
			// Should be Active
			if chunk == nil || chunk.GetState() == types.ChunkStateUnloaded {
				_ = cm.requestLoad(coord)
			} else {
				state := chunk.GetState()
				switch state {
				case types.ChunkStatePreloaded, types.ChunkStateInactive:
					if err := cm.activateChunkInternal(coord, chunk); err != nil {
						cm.logger.Warn("failed to activate chunk (activateChunkInternal)",
							zap.Int("chunk_x", coord.X),
							zap.Int("chunk_y", coord.Y),
							zap.Error(err),
						)
					} else {
						activatedChunks = append(activatedChunks, coord)
					}
				case types.ChunkStateActive:
					if len(chunk.GetRawObjects()) > 0 && cm.activationRetryDue(coord, now) {
						if err := cm.activateChunkInternal(coord, chunk); err != nil {
							cm.logger.Warn("failed to retry object activation in chunk",
								zap.Int("chunk_x", coord.X),
								zap.Int("chunk_y", coord.Y),
								zap.Error(err),
							)
						}
					}
					// Already active, ensure it's in cache
					activatedChunks = append(activatedChunks, coord)
				}
			}
		} else if snapshot.preloadCount > 0 {
			// Should be Preloaded
			if chunk == nil || chunk.GetState() == types.ChunkStateUnloaded {
				_ = cm.requestLoad(coord)
			} else {
				state := chunk.GetState()
				switch state {
				case types.ChunkStateActive:
					if cm.deactivateChunkWhenDue(chunk, now) {
						deactivatedChunks = append(deactivatedChunks, coord)
					}
				case types.ChunkStateInactive:
					chunk.SetState(types.ChunkStatePreloaded)
					cm.lruCache.Remove(coord)
				}
			}
		} else {
			// No interest -> Inactive
			deactivationFailed := false
			if chunk != nil {
				state := chunk.GetState()
				switch state {
				case types.ChunkStateActive:
					if !cm.deactivateChunkWhenDue(chunk, now) {
						deactivationFailed = true
					} else {
						chunk.SetState(types.ChunkStateInactive)
						cm.lruCache.Add(coord, chunk)
						deactivatedChunks = append(deactivatedChunks, coord)
					}
				case types.ChunkStatePreloaded:
					chunk.SetState(types.ChunkStateInactive)
					cm.lruCache.Add(coord, chunk)
				case types.ChunkStateInactive:
					// Eviction can remove a pinned entry before its callback declines
					// persistence. The final unpin schedules this shard-owned repair.
					if !cm.lruCache.Contains(coord) {
						cm.lruCache.Add(coord, chunk)
					}
				}
			}

			// Clean up empty interest
			cm.interestMu.Lock()
			// Retain failed chunks so a due retry can find them without new AOI activity.
			if interest, exists := cm.chunkInterests[coord]; exists && interest.isEmpty() && !deactivationFailed {
				delete(cm.chunkInterests, coord)
			}
			cm.interestMu.Unlock()
		}
	}

	// Update cached active chunks
	cm.activeChunksMu.Lock()
	for _, coord := range activatedChunks {
		cm.activeChunks[coord] = struct{}{}
	}
	for _, coord := range deactivatedChunks {
		delete(cm.activeChunks, coord)
	}
	cm.activeChunksMu.Unlock()
}

func (cm *ChunkManager) getChunkUnsafe(coord types.ChunkCoord) *core.Chunk {
	cm.chunksMu.RLock()
	chunk := cm.chunks[coord]
	cm.chunksMu.RUnlock()
	return chunk
}

func (cm *ChunkManager) loadWorker() {
	defer cm.wg.Done()

	for {
		select {
		case <-cm.stopCh:
			return
		case req := <-cm.loadQueue:
			// A worker frees a queue slot before DB I/O; refill it immediately for backlogged loads.
			cm.loadMu.Lock()
			cm.dispatchPendingLoadsLocked()
			cm.loadMu.Unlock()

			req.err = cm.loadChunkFromDB(req.coord)
			cm.loadMu.Lock()
			delete(cm.loadRequests, req.coord)
			close(req.done)
			cm.loadMu.Unlock()
		}
	}
}

func (cm *ChunkManager) saveWorker() {
	defer cm.wg.Done()

	for {
		select {
		case <-cm.stopCh:
			return
		case req := <-cm.saveQueue:
			if req.job != nil {
				req.job.Complete(req.job.Run())
			} else {
				cm.safeSaveAndRemove(req.coord, req.chunk)
			}
		}
	}
}

func (cm *ChunkManager) loadChunkFromDB(coord types.ChunkCoord) error {
	gate := cm.persistenceFor(coord)
	gate.ioMu.Lock()
	defer gate.ioMu.Unlock()
	cm.chunksMu.Lock()
	chunk, exists := cm.chunks[coord]
	if !exists {
		chunk = core.NewChunk(coord, cm.region, cm.layer, _const.ChunkSize)
		cm.chunks[coord] = chunk
	}
	state := chunk.GetState()
	if state != types.ChunkStateUnloaded {
		cm.chunksMu.Unlock()
		if state == types.ChunkStateLoading {
			return ErrChunkNotLoaded
		}
		return nil
	}
	chunk.SetState(types.ChunkStateLoading)
	cm.chunksMu.Unlock()

	if err := chunk.LoadFromDB(cm.db, cm.region, cm.layer, cm.logger); err != nil {
		cm.logger.Error("failed to load chunk from database",
			zap.Int("chunk_x", coord.X),
			zap.Int("chunk_y", coord.Y),
			zap.Error(err),
		)
		chunk.SetState(types.ChunkStateUnloaded)
		return err
	}

	cm.streamMu.Lock()
	cm.interestMu.RLock()
	interest, hasInterest := cm.chunkInterests[coord]
	hasAnyInterest := hasInterest && !interest.isEmpty()
	cm.interestMu.RUnlock()

	// Reconcile loaded chunk state with the latest interests.
	// Do not activate here: load workers run off the shard tick thread and must not mutate ECS world state.
	// If a load request outlives AOI changes, move stale chunk to Inactive so it can be evicted.
	if !hasAnyInterest {
		chunk.SetState(types.ChunkStateInactive)
		cm.lruCache.Add(coord, chunk)
	}
	cm.streamMu.Unlock()
	cm.readyMu.Lock()
	cm.readyChunks[coord] = struct{}{}
	cm.readyMu.Unlock()

	return nil
}

func (cm *ChunkManager) onEvict(coord types.ChunkCoord, chunk *core.Chunk) {
	if chunk == nil {
		return
	}

	// Don't save if chunk manager is stopped
	if atomic.LoadInt32(&cm.stopped) != 0 {
		return
	}
	if cm.persistenceFor(coord).pins.Load() > 0 {
		return
	}

	// Check if any entity is still interested in this chunk
	cm.interestMu.RLock()
	interest, hasInterest := cm.chunkInterests[coord]
	isInterested := hasInterest && !interest.isEmpty()
	cm.interestMu.RUnlock()

	if isInterested {
		return
	}

	atomic.AddInt64(&cm.stats.SaveRequests, 1)

	select {
	case cm.saveQueue <- saveRequest{coord: coord, chunk: chunk}:
	default:
		cm.logger.Warn("save queue full, scheduling retry",
			zap.Int("chunk_x", coord.X),
			zap.Int("chunk_y", coord.Y),
		)
		cm.scheduleSaveRetry(coord, chunk)
	}
}

func (cm *ChunkManager) safeSaveAndRemove(coord types.ChunkCoord, chunk *core.Chunk) {
	gate := cm.persistenceFor(coord)
	gate.ioMu.Lock()
	defer gate.ioMu.Unlock()
	if gate.pins.Load() > 0 {
		return
	}
	// Повторная проверка interest
	cm.interestMu.RLock()
	interest, hasInterest := cm.chunkInterests[coord]
	isInterested := hasInterest && !interest.isEmpty()
	cm.interestMu.RUnlock()

	if isInterested {
		cm.logger.Debug("chunk became interested during save, keeping in memory",
			zap.Int("chunk_x", coord.X),
			zap.Int("chunk_y", coord.Y),
		)
		return
	}

	if chunk.GetState() != types.ChunkStateInactive || cm.GetChunkFast(coord) != chunk {
		return
	}

	// Save to DB only if chunk has dirty state
	if chunk.IsDirty(cm.world) {
		if err := chunk.SaveToDB(cm.db, cm.world, cm.objectFactory, cm.logger); err != nil {
			cm.logger.Error("failed to save inactive chunk", zap.Any("coord", coord), zap.Error(err))
			cm.scheduleSaveRetry(coord, chunk)
			return
		}
	}

	// Serialize the final checks with AOI changes and new tile edits.
	cm.streamMu.Lock()
	defer cm.streamMu.Unlock()
	cm.chunksMu.Lock()
	currentChunk := cm.chunks[coord]

	if currentChunk == chunk {

		cm.interestMu.RLock()
		interest, hasInterest := cm.chunkInterests[coord]
		stillNotInterested := !hasInterest || interest.isEmpty()
		cm.interestMu.RUnlock()

		if stillNotInterested && chunk.GetState() == types.ChunkStateInactive {
			if chunk.IsDirty(cm.world) {
				cm.scheduleSaveRetry(coord, chunk)
			} else {
				delete(cm.chunks, coord)
			}
		}
	}
	cm.chunksMu.Unlock()
}

// IsWithinWorldBounds checks if a chunk coordinate is within world boundaries.
func (cm *ChunkManager) IsWithinWorldBounds(coord types.ChunkCoord) bool {
	minX := cm.cfg.Game.WorldMinXChunks
	minY := cm.cfg.Game.WorldMinYChunks
	maxX := minX + cm.cfg.Game.WorldWidthChunks
	maxY := minY + cm.cfg.Game.WorldHeightChunks

	return coord.X >= minX && coord.X < maxX && coord.Y >= minY && coord.Y < maxY
}

func (cm *ChunkManager) GetChunk(coord types.ChunkCoord) *core.Chunk {
	if !cm.IsWithinWorldBounds(coord) {
		return nil
	}

	cm.chunksMu.RLock()
	chunk := cm.chunks[coord]
	cm.chunksMu.RUnlock()

	if chunk != nil {
		atomic.AddInt64(&cm.stats.CacheHits, 1)
	} else {
		atomic.AddInt64(&cm.stats.CacheMisses, 1)
	}

	return chunk
}

// GetChunkFast returns chunk pointer without cache hit/miss stats updates.
// Intended for hot paths where atomics would dominate profile noise.
func (cm *ChunkManager) GetChunkFast(coord types.ChunkCoord) *core.Chunk {
	if !cm.IsWithinWorldBounds(coord) {
		return nil
	}

	cm.chunksMu.RLock()
	chunk := cm.chunks[coord]
	cm.chunksMu.RUnlock()
	return chunk
}

func (cm *ChunkManager) requestLoad(coord types.ChunkCoord) bool {
	_, accepted := cm.getOrCreateLoadRequest(coord)
	return accepted
}

func (cm *ChunkManager) getOrCreateLoadRequest(coord types.ChunkCoord) (*loadRequest, bool) {
	atomic.AddInt64(&cm.stats.LoadRequests, 1)

	cm.loadMu.Lock()
	defer cm.loadMu.Unlock()
	if atomic.LoadInt32(&cm.stopped) != 0 {
		return nil, false
	}
	if req, exists := cm.loadRequests[coord]; exists {
		return req, true
	}

	req := &loadRequest{coord: coord, done: make(chan struct{})}
	cm.loadRequests[coord] = req
	cm.pendingLoads = append(cm.pendingLoads, req)
	cm.dispatchPendingLoadsLocked()
	if len(cm.pendingLoads) > 0 {
		atomic.AddInt64(&cm.stats.LoadBackpressure, 1)
	}
	return req, true
}

func (cm *ChunkManager) dispatchPendingLoadsLocked() {
	for len(cm.pendingLoads) > 0 {
		select {
		case cm.loadQueue <- cm.pendingLoads[0]:
			cm.pendingLoads[0] = nil
			cm.pendingLoads = cm.pendingLoads[1:]
		default:
			return
		}
	}
}

func (cm *ChunkManager) WaitPreloaded(ctx context.Context, coord types.ChunkCoord) error {
	chunk := cm.GetChunkFast(coord)
	if chunk != nil {
		state := chunk.GetState()
		if state == types.ChunkStatePreloaded || state == types.ChunkStateActive || state == types.ChunkStateInactive {
			return nil
		}
	}

	req, accepted := cm.getOrCreateLoadRequest(coord)
	if !accepted {
		return ErrChunkNotLoaded
	}

	select {
	case <-req.done:
		if req.err != nil {
			return fmt.Errorf("load chunk %v: %w", coord, req.err)
		}
		chunk = cm.GetChunkFast(coord)
		if chunk == nil {
			return ErrChunkNotLoaded
		}
		state := chunk.GetState()
		if state != types.ChunkStatePreloaded && state != types.ChunkStateActive && state != types.ChunkStateInactive {
			return ErrChunkNotLoaded
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-cm.stopCh:
		return ErrChunkNotLoaded
	}
}

// activationWindow bounds preparation by the same drops and removal holes
// that activation can visit. Limit speculative work on ordinary rows too when
// few handles are free. Failed builds and live duplicates may cost no handles.
func (cm *ChunkManager) activationWindow(coord types.ChunkCoord, objects []*repository.Object) []*repository.Object {
	drops := cm.remainingDroppedActivations
	free := cm.world.EntityCapacity() - cm.world.EntityCount()
	limit := min(len(objects), free+committedDroppedActivationBudget)
	if free > 0 && limit <= drops {
		return objects[:limit:limit]
	}
	for i, raw := range objects[:limit] {
		if raw == nil || raw.DeletedAt.Valid || raw.TypeID == _const.DroppedItemTypeID {
			if drops == 0 {
				return objects[:i:i]
			}
			drops--
		} else if free == 0 && !cm.world.Alive(cm.world.GetHandleByEntityID(types.EntityID(raw.ID))) {
			cm.warnActivationCapacity(coord, len(objects)-i)
			return objects[:i:i]
		}
	}
	return objects[:limit:limit]
}

// activateChunkInternal activates a chunk by building entities from raw objects.
// The caller holds the owning shard and stream locks.
func (cm *ChunkManager) activateChunkInternal(coord types.ChunkCoord, chunk *core.Chunk) error {
	gate := cm.persistenceFor(coord)
	if !gate.ioMu.TryLock() {
		cm.markPersistenceReady(coord)
		return ErrChunkPersistenceBusy
	}
	defer gate.ioMu.Unlock()
	if gate.pins.Load() > 0 && chunk.GetState() != types.ChunkStateActive {
		return ErrChunkPersistenceBusy
	}
	state := chunk.GetState()
	if state == types.ChunkStateUnloaded || state == types.ChunkStateLoading {
		return ErrChunkNotLoaded
	}
	rawStart, rawObjects := chunk.GetRawActivationObjects()
	if state == types.ChunkStateActive && len(rawObjects) == 0 {
		cm.clearActivationRetry(coord)
		return nil
	}
	if cm.activationPreparer != nil && len(rawObjects) > 0 {
		window := cm.activationWindow(coord, rawObjects)
		if len(window) > 0 {
			if err := cm.activationPreparer(chunk, window); err != nil {
				return fmt.Errorf("prepare chunk activation %v: %w", coord, err)
			}
			// Preparation may replace rows or reallocate the cache.
			rawStart, rawObjects = chunk.GetRawActivationObjects()
		}
		rawObjects = rawObjects[:min(len(window), len(rawObjects))]
	}
	rawInventoriesByOwner := chunk.GetRawInventoriesByOwner()
	var retainedStorage [committedDroppedActivationBudget]*repository.Object
	failedRawObjects := retainedStorage[:0:min(len(rawObjects), committedDroppedActivationBudget)]
	retainRawObject := func(raw *repository.Object) {
		failedRawObjects = append(failedRawObjects, raw)
	}
	spatial := chunk.Spatial()
	var behaviorHandles []types.Handle
	var preRecomputeDirty map[types.Handle]bool
	visited := 0

	for index, raw := range rawObjects {
		// Durable removal leaves a hole instead of shifting an arbitrary backlog.
		// Such holes share the drop budget and disappear with the visited prefix.
		if raw == nil || raw.DeletedAt.Valid {
			if cm.remainingDroppedActivations == 0 {
				break
			}
			cm.remainingDroppedActivations--
			visited = index + 1
			continue
		}
		if raw.TypeID == _const.DroppedItemTypeID {
			if cm.remainingDroppedActivations == 0 {
				break
			}
			cm.remainingDroppedActivations--
		}
		// A retained cache row must never replace the authoritative live handle,
		// including on first activation after a transfer.
		if cm.world.Alive(cm.world.GetHandleByEntityID(types.EntityID(raw.ID))) {
			visited = index + 1
			continue
		}
		if raw.TypeID != _const.DroppedItemTypeID && cm.world.EntityCount() >= cm.world.EntityCapacity() {
			// Every remaining allocation would fail until another entity despawns.
			// Keep the raw snapshots so the normal activation retry can finish later.
			cm.warnActivationCapacity(coord, len(rawObjects)-index)
			break
		}
		visited = index + 1
		h, err := cm.objectFactory.BuildForChunk(cm.world, raw, rawInventoriesByOwner[types.EntityID(raw.ID)])
		if err != nil {
			if errors.Is(err, ecs.ErrEntityCapacityExhausted) {
				cm.warnActivationCapacity(coord, len(rawObjects)-index)
				if raw.TypeID == _const.DroppedItemTypeID && cm.world.EntityCount() < cm.world.EntityCapacity() {
					// A smaller drop may fit even when this inventory tree cannot.
					// Retain it for retry; the shared drop budget bounds this search.
					retainRawObject(raw)
					continue
				}
				visited = index
				break
			}
			if errors.Is(err, ErrDroppedItemExpired) {
				cm.queueExpiredDropRaw(chunk, raw)
				retainRawObject(raw)
				continue
			}
			cm.logger.Error("failed to build object",
				zap.Int64("object_id", raw.ID),
				zap.Int("type_id", raw.TypeID),
				zap.Error(err),
			)
			retainRawObject(raw)
			continue
		}

		ecs.AddComponent(cm.world, h, components.ChunkRef{
			CurrentChunkX: coord.X,
			CurrentChunkY: coord.Y,
		})

		restoredState, stateErr := cm.objectFactory.DeserializeObjectState(raw)
		if stateErr != nil {
			cm.logger.Warn("failed to deserialize object state, using nil",
				zap.Int64("object_id", raw.ID),
				zap.Error(stateErr),
			)
		}

		// Preserve HP restored by Build; dropped items may not have state yet.
		state, _ := ecs.GetComponent[components.ObjectInternalState](cm.world, h)
		state.State = restoredState
		state.Flags = nil
		state.IsDirty = false
		ecs.AddComponent(cm.world, h, state)
		cm.objectFactory.RestoreDerivedComponentsFromState(cm.world, h)

		isStatic := cm.objectFactory.IsStatic(raw)
		exposeObject := true
		if info, hasInfo := ecs.GetComponent[components.EntityInfo](cm.world, h); hasInfo && len(info.Behaviors) > 0 {
			if cm.behaviorRegistry != nil {
				if initErr := cm.behaviorRegistry.InitObjectBehaviors(&contracts.BehaviorObjectInitContext{
					World:      cm.world,
					Handle:     h,
					EntityID:   types.EntityID(raw.ID),
					EntityType: info.TypeID,
					Reason:     contracts.ObjectBehaviorInitReasonRestore,
				}, info.Behaviors); initErr != nil {
					cm.logger.Warn("failed to init restored object behaviors",
						zap.Int64("object_id", raw.ID),
						zap.Error(initErr),
					)
				}
			}
			if cm.restoreReconciler != nil {
				exposeObject = cm.restoreReconciler.ReconcileRestoredObject(cm.world, h)
			}
			if exposeObject {
				if behaviorHandles == nil {
					capacity := min(len(rawObjects), committedDroppedActivationBudget)
					behaviorHandles = make([]types.Handle, 0, capacity)
					preRecomputeDirty = make(map[types.Handle]bool, capacity)
				}
				if state, hasState := ecs.GetComponent[components.ObjectInternalState](cm.world, h); hasState {
					preRecomputeDirty[h] = state.IsDirty
				}
				behaviorHandles = append(behaviorHandles, h)
			}
		}

		if !exposeObject || !cm.world.Alive(h) {
			continue
		}
		if isStatic {
			spatial.AddStatic(h, raw.X, raw.Y)
		} else {
			spatial.AddDynamic(h, raw.X, raw.Y)
		}
	}

	// Force initial behavior computation on activation (no lazy defer).
	ecssystems.RecomputeObjectBehaviorsNow(cm.world, cm.eventBus, cm.logger, cm.behaviorRegistry, behaviorHandles)
	// Recompute updates runtime flags/appearance and must not implicitly make restored objects persistent-dirty.
	for _, h := range behaviorHandles {
		dirtyBeforeRecompute, tracked := preRecomputeDirty[h]
		if !tracked {
			continue
		}
		ecs.WithComponent(cm.world, h, func(state *components.ObjectInternalState) {
			state.IsDirty = dirtyBeforeRecompute
		})
	}

	chunk.RetainRawActivationRange(rawStart, visited, failedRawObjects)
	if len(chunk.GetRawObjects()) > 0 {
		cm.scheduleActivationRetry(coord, time.Now())
	} else {
		cm.clearActivationRetry(coord)
	}
	chunk.SetState(types.ChunkStateActive)
	cm.lruCache.Remove(coord)

	cm.activeChunksMu.Lock()
	cm.activeChunks[coord] = struct{}{}
	cm.activeChunksMu.Unlock()

	return nil
}

func (cm *ChunkManager) warnActivationCapacity(coord types.ChunkCoord, deferredCount int) {
	now := time.Now()
	if !cm.lastActivationCapacityWarning.IsZero() && now.Sub(cm.lastActivationCapacityWarning) < activationCapacityLogInterval {
		return
	}
	cm.lastActivationCapacityWarning = now
	cm.logger.Warn("Chunk activation deferred: insufficient ECS entity capacity",
		zap.Int("active_entities", cm.world.EntityCount()),
		zap.Int("entity_capacity", cm.world.EntityCapacity()),
		zap.Int("deferred_objects", deferredCount),
		zap.Int("chunk_x", coord.X),
		zap.Int("chunk_y", coord.Y),
	)
}

// deactivateChunkInternal deactivates a chunk by serializing entities to raw objects
func (cm *ChunkManager) deactivateChunkInternal(chunk *core.Chunk) error {
	gate := cm.persistenceFor(chunk.Coord)
	if !gate.ioMu.TryLock() {
		return ErrChunkPersistenceBusy
	}
	defer gate.ioMu.Unlock()
	if gate.pins.Load() > 0 {
		return ErrChunkPersistenceBusy
	}
	if chunk.GetState() != types.ChunkStateActive {
		return nil
	}

	// Preserve dirty state from active runtime objects/tiles before despawn.
	wasDirty := chunk.IsDirty(cm.world)

	handles := chunk.GetHandles()
	retainedRawObjects := chunk.GetRawObjects()
	retainedRawInventoriesByOwner := chunk.GetRawInventoriesByOwner()
	retainedRawDirtyObjectIDs := chunk.GetRawDirtyObjectIDs()
	deletedObjectIDs := chunk.GetDeletedObjectIDs()
	rawObjects := make([]*repository.Object, 0, len(handles)+len(retainedRawObjects))
	rawInventoriesByOwner := make(map[types.EntityID][]repository.Inventory, len(handles))
	rawDirtyObjectIDs := make(map[types.EntityID]struct{}, len(handles))
	activeObjectIDs := make(map[types.EntityID]struct{}, len(handles))
	type deactivationEntity struct {
		handle                   types.Handle
		hasPersistentInventories bool
	}
	entitiesToDespawn := make([]deactivationEntity, 0, len(handles))

	for _, h := range handles {
		if !cm.world.Alive(h) {
			continue
		}
		if ecs.InventoryHandleReserved(cm.world, h) {
			return ErrChunkPersistenceBusy
		}
		if objectID, hasID := cm.world.GetExternalID(h); hasID {
			activeObjectIDs[objectID] = struct{}{}
		}

		entityInfo, hasEntityInfo := ecs.GetComponent[components.EntityInfo](cm.world, h)
		internalState, hasInternalState := ecs.GetComponent[components.ObjectInternalState](cm.world, h)
		objectDirty := hasInternalState && internalState.IsDirty
		hasPersistentInventories := false
		if hasEntityInfo {
			hasPersistentInventories = cm.objectFactory.HasPersistentInventories(entityInfo.TypeID, entityInfo.Behaviors)
		}

		obj, err := cm.objectFactory.Serialize(cm.world, h)
		if err != nil {
			return fmt.Errorf("serialize object handle %v in chunk %v for deactivation: %w", h, chunk.Coord, err)
		}
		if obj != nil {
			rawObjects = append(rawObjects, obj)
			objectID := types.EntityID(obj.ID)
			_, pendingRawWrite := retainedRawDirtyObjectIDs[objectID]
			if objectDirty || pendingRawWrite {
				rawDirtyObjectIDs[objectID] = struct{}{}
			}
			if hasPersistentInventories {
				objectInventories, invErr := cm.objectFactory.SerializeObjectInventories(cm.world, h)
				if invErr != nil {
					return fmt.Errorf("serialize inventories for object %d in chunk %v for deactivation: %w", obj.ID, chunk.Coord, invErr)
				}
				if len(objectInventories) > 0 {
					rawInventoriesByOwner[types.EntityID(obj.ID)] = append(rawInventoriesByOwner[types.EntityID(obj.ID)], objectInventories...)
				}
			}
		}
		entitiesToDespawn = append(entitiesToDespawn, deactivationEntity{handle: h, hasPersistentInventories: hasPersistentInventories})
	}
	for _, raw := range retainedRawObjects {
		if raw == nil {
			continue
		}
		objectID := types.EntityID(raw.ID)
		if _, active := activeObjectIDs[objectID]; active {
			continue
		}
		if _, deleted := deletedObjectIDs[objectID]; deleted {
			continue
		}
		rawObjects = append(rawObjects, raw)
		if inventories, ok := retainedRawInventoriesByOwner[objectID]; ok {
			rawInventoriesByOwner[objectID] = inventories
		}
		if _, dirty := retainedRawDirtyObjectIDs[objectID]; dirty {
			rawDirtyObjectIDs[objectID] = struct{}{}
		}
	}

	// Keep the entire active chunk intact until every object and inventory has a snapshot.
	for _, entity := range entitiesToDespawn {
		h := entity.handle
		if !cm.world.Alive(h) {
			continue
		}
		// Despawn all inventory container entities owned by this object.
		// Container entities are spawned without external IDs and are not tracked by chunk handles.
		if entity.hasPersistentInventories {
			extID, hasExtID := ecs.GetComponent[ecs.ExternalID](cm.world, h)
			if !hasExtID {
				cm.world.Despawn(h)
				continue
			}
			// Snapshot and cleanup follow the same complete inventory tree. Every
			// object has already been captured before any runtime entity is removed.
			lifecycle.DeleteOwnedInventoryContainers(cm.world, extID.ID)
		}
		cm.world.Despawn(h)
	}

	chunk.SetRawObjects(rawObjects)
	chunk.SetRawInventoriesByOwner(rawInventoriesByOwner)
	chunk.SetRawDirtyObjectIDs(rawDirtyObjectIDs)
	if wasDirty {
		chunk.MarkRawDataDirty()
	} else {
		chunk.ClearRawDataDirty()
		chunk.ClearRawDirtyObjectIDs()
	}
	chunk.ClearHandles()
	chunk.SetState(types.ChunkStatePreloaded)
	cm.clearActivationRetry(chunk.Coord)

	return nil
}

func (cm *ChunkManager) PreloadChunksAround(center types.ChunkCoord) {
	radius := cm.cfg.Game.PlayerPreloadChunkRadius

	for dy := -radius; dy <= radius; dy++ {
		for dx := -radius; dx <= radius; dx++ {
			coord := types.ChunkCoord{X: center.X + dx, Y: center.Y + dy}

			// Skip chunks outside world bounds
			if !cm.IsWithinWorldBounds(coord) {
				continue
			}

			chunk := cm.GetChunkFast(coord)
			if chunk == nil || chunk.GetState() == types.ChunkStateUnloaded {
				_ = cm.requestLoad(coord)
			}
		}
	}
}

func (cm *ChunkManager) ActiveChunks() []*core.Chunk {
	// Fast path: read from cached active chunks
	cm.activeChunksMu.RLock()
	coords := make([]types.ChunkCoord, 0, len(cm.activeChunks))
	for coord := range cm.activeChunks {
		coords = append(coords, coord)
	}
	cm.activeChunksMu.RUnlock()

	chunks := make([]*core.Chunk, 0, len(coords))
	for _, coord := range coords {
		if chunk := cm.GetChunkFast(coord); chunk != nil {
			chunks = append(chunks, chunk)
		}
	}
	return chunks
}

func (cm *ChunkManager) ActiveChunkCoords() []types.ChunkCoord {
	// Fast path: read from cached active chunks
	cm.activeChunksMu.RLock()
	defer cm.activeChunksMu.RUnlock()

	coords := make([]types.ChunkCoord, 0, len(cm.activeChunks))
	for coord := range cm.activeChunks {
		coords = append(coords, coord)
	}
	return coords
}

func (cm *ChunkManager) GetEntityActiveChunks(entityID types.EntityID) []*core.Chunk {
	cm.aoiMu.RLock()
	aoi, exists := cm.entityAOIs[entityID]
	if !exists {
		cm.aoiMu.RUnlock()
		return nil
	}
	activeCoords := make([]types.ChunkCoord, 0, len(aoi.ActiveChunks))
	for coord := range aoi.ActiveChunks {
		activeCoords = append(activeCoords, coord)
	}
	cm.aoiMu.RUnlock()

	chunks := make([]*core.Chunk, 0, len(activeCoords))
	for _, coord := range activeCoords {
		if chunk := cm.GetChunkFast(coord); chunk != nil && chunk.GetState() == types.ChunkStateActive {
			chunks = append(chunks, chunk)
		}
	}
	return chunks
}

// GetEntityChunk returns the chunk coordinate where the entity is currently located
func (cm *ChunkManager) GetEntityChunk(entityID types.EntityID) (*core.Chunk, bool) {
	cm.aoiMu.RLock()
	aoi, exists := cm.entityAOIs[entityID]
	if !exists {
		cm.aoiMu.RUnlock()
		return nil, false
	}
	centerChunk := aoi.CenterChunk
	cm.aoiMu.RUnlock()

	// Verify the entity actually exists in an active chunk
	chunk := cm.GetChunkFast(centerChunk)
	if chunk == nil || chunk.GetState() != types.ChunkStateActive {
		return nil, false
	}

	return chunk, true
}

func (cm *ChunkManager) Stats() ChunkStats {
	var activeCount int64
	var preloadedCount int64
	var inactiveCount int64

	cm.chunksMu.RLock()
	for _, chunk := range cm.chunks {
		if chunk == nil {
			continue
		}
		switch chunk.GetState() {
		case types.ChunkStateActive:
			activeCount++
		case types.ChunkStatePreloaded:
			preloadedCount++
		case types.ChunkStateInactive:
			inactiveCount++
		}
	}
	cm.chunksMu.RUnlock()
	cm.loadMu.Lock()
	pendingLoads := int64(len(cm.pendingLoads))
	cm.loadMu.Unlock()

	return ChunkStats{
		ActiveCount:      activeCount,
		PreloadedCount:   preloadedCount,
		InactiveCount:    inactiveCount,
		LoadRequests:     atomic.LoadInt64(&cm.stats.LoadRequests),
		LoadBackpressure: atomic.LoadInt64(&cm.stats.LoadBackpressure),
		PendingLoads:     pendingLoads,
		SaveRequests:     atomic.LoadInt64(&cm.stats.SaveRequests),
		CacheHits:        atomic.LoadInt64(&cm.stats.CacheHits),
		CacheMisses:      atomic.LoadInt64(&cm.stats.CacheMisses),
	}
}

func (cm *ChunkManager) Update(dt float64) {
	cm.remainingDroppedActivations = committedDroppedActivationBudget
	cm.updateExpiredDrops()
	cm.readyMu.Lock()
	now := time.Now()
	if len(cm.readyChunks) == 0 && !cm.hasDueActivationRetryLocked(now) && !cm.hasDueDeactivationRetryLocked(now) {
		cm.readyMu.Unlock()
		return
	}
	ready := cm.readyChunks
	cm.readyChunks = make(map[types.ChunkCoord]struct{})
	cm.readyMu.Unlock()
	cm.streamMu.Lock()
	defer cm.streamMu.Unlock()
	cm.recalculateChunkStates()
	cm.aoiMu.RLock()
	defer cm.aoiMu.RUnlock()
	for _, aoi := range cm.entityAOIs {
		for coord := range ready {
			if _, active := aoi.ActiveChunks[coord]; active {
				cm.publishChunkLoad(aoi, coord)
			}
		}
	}
}

func (cm *ChunkManager) Stop() {
	// Set stopped flag to prevent LRU evictions from saving
	atomic.StoreInt32(&cm.stopped, 1)

	close(cm.stopCh)
	cm.wg.Wait()

	// Now purge the LRU cache - evictions won't save because stopped flag is set
	cm.lruCache.Purge()

	// Collect all chunks that need saving
	cm.chunksMu.RLock()
	allCoords := make([]types.ChunkCoord, 0, len(cm.chunks))
	for coord := range cm.chunks {
		allCoords = append(allCoords, coord)
	}
	cm.chunksMu.RUnlock()

	// Save chunks in parallel using worker pool
	numWorkers := cm.cfg.Game.SaveWorkers
	if numWorkers <= 0 {
		numWorkers = 1
	}

	workCh := make(chan types.ChunkCoord, numWorkers)
	var wg sync.WaitGroup

	// Start save workers
	var savedCount, failedCount int64
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for coord := range workCh {
				if chunk := cm.GetChunkFast(coord); chunk != nil {
					gate := cm.persistenceFor(coord)
					gate.ioMu.Lock()
					if gate.pins.Load() > 0 {
						atomic.AddInt64(&failedCount, 1)
						cm.logger.Error("chunk still has pending persistence during shutdown", zap.Any("coord", coord))
						gate.ioMu.Unlock()
						continue
					}
					state := chunk.GetState()
					if state == types.ChunkStateActive || state == types.ChunkStatePreloaded || state == types.ChunkStateInactive {
						if chunk.IsDirty(cm.world) {
							if err := chunk.SaveToDB(cm.db, cm.world, cm.objectFactory, cm.logger); err != nil {
								atomic.AddInt64(&failedCount, 1)
								cm.logger.Error("failed to save chunk during shutdown", zap.Any("coord", coord), zap.Error(err))
							} else {
								atomic.AddInt64(&savedCount, 1)
							}
						}
					}
					gate.ioMu.Unlock()
				}
			}
		}()
	}

	// Send work to workers
	for _, coord := range allCoords {
		workCh <- coord
	}
	close(workCh)

	// Wait for all saves to finish
	wg.Wait()

	cm.logger.Info("chunk manager stopped",
		zap.Int("layer", cm.layer),
		zap.Int("chunks_total", len(allCoords)),
		zap.Int64("chunks_saved", savedCount),
		zap.Int64("chunks_failed", failedCount),
	)
}

func (cm *ChunkManager) ObjectFactory() *ObjectFactory {
	return cm.objectFactory
}

// AddStaticToChunkSpatial adds a static entity to the chunk's spatial hash.
// Used by inventory executor to register runtime-spawned dropped items.
func (cm *ChunkManager) AddStaticToChunkSpatial(handle types.Handle, chunkX, chunkY, x, y int) {
	coord := types.ChunkCoord{X: chunkX, Y: chunkY}
	chunk := cm.GetChunkFast(coord)
	if chunk == nil || chunk.GetState() != types.ChunkStateActive {
		return
	}
	chunk.Spatial().AddStatic(handle, x, y)
}

// RemoveStaticFromChunkSpatial removes a static entity from the chunk's spatial hash.
// Used by inventory executor to unregister dropped items on pickup.
func (cm *ChunkManager) RemoveStaticFromChunkSpatial(handle types.Handle, chunkX, chunkY, x, y int) {
	coord := types.ChunkCoord{X: chunkX, Y: chunkY}
	chunk := cm.GetChunkFast(coord)
	if chunk == nil || chunk.GetState() != types.ChunkStateActive {
		return
	}
	chunk.Spatial().RemoveStatic(handle, x, y)
}

func (cm *ChunkManager) GetTileID(tileX, tileY int) (byte, bool) {
	chunkSize := _const.ChunkSize
	chunkCoord := types.ChunkCoord{
		X: mathutil.FloorDiv(tileX, chunkSize),
		Y: mathutil.FloorDiv(tileY, chunkSize),
	}
	chunk := cm.GetChunk(chunkCoord)
	if chunk == nil || chunk.GetState() != types.ChunkStateActive {
		return 0, false
	}

	localTileX := tileX % chunkSize
	localTileY := tileY % chunkSize
	if localTileX < 0 {
		localTileX += chunkSize
	}
	if localTileY < 0 {
		localTileY += chunkSize
	}
	return chunk.TileID(localTileX, localTileY, chunkSize)
}

func (cm *ChunkManager) IsTilePassable(tileX, tileY int) bool {
	chunkSize := _const.ChunkSize
	chunkCoord := types.ChunkCoord{
		X: tileX / chunkSize,
		Y: tileY / chunkSize,
	}

	chunk := cm.GetChunk(chunkCoord)
	if chunk == nil {
		return false
	}

	localTileX := tileX % chunkSize
	localTileY := tileY % chunkSize
	if localTileX < 0 {
		localTileX += chunkSize
	}
	if localTileY < 0 {
		localTileY += chunkSize
	}

	return chunk.IsTilePassable(localTileX, localTileY, chunkSize)
}

func (cm *ChunkManager) IsTileSwimmable(tileX, tileY int) bool {
	chunkSize := _const.ChunkSize
	chunkCoord := types.ChunkCoord{
		X: tileX / chunkSize,
		Y: tileY / chunkSize,
	}

	chunk := cm.GetChunk(chunkCoord)
	if chunk == nil {
		return false
	}

	localTileX := tileX % chunkSize
	localTileY := tileY % chunkSize
	if localTileX < 0 {
		localTileX += chunkSize
	}
	if localTileY < 0 {
		localTileY += chunkSize
	}

	return chunk.IsTileSwimmable(localTileX, localTileY, chunkSize)
}
