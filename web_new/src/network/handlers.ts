import { proto } from './proto/packets.js'
import { messageDispatcher } from './MessageDispatcher'
import { useGameStore, type EntityMovement } from '@/stores/gameStore'
import { gameFacade, moveController, playerCommandController, soundManager } from '@/game'
import { DEBUG_MOVEMENT } from '@/constants/game'
import { initializeAudio, localAudioController, worldAudioReceiver } from '@/game/audioRuntime'
import { decodeCharacterVisual } from '@/types/characterVisual'
import { decodeActionAnimation } from '@/types/actionAnimation'
import { acceptCombatTelegraph, decodeCombatTelegraph } from '@/types/combatTelegraph'
import { decodeNonzeroUint64 } from '@/types/networkIdentity'
import { serverConstants } from './ServerConstants'
import { gameConnection } from './GameConnection'
import { ChunkStreamGuard } from './ChunkStreamGuard'
import { AttackResultReceiver } from './AttackResultReceiver'
import { ActionExecutionReceiver } from './ActionExecutionReceiver'

const chunkStream = new ChunkStreamGuard()
const attackResults = new AttackResultReceiver()
const actionExecutions = new ActionExecutionReceiver({
  showAttackSector: (angle, sector) => gameFacade.showAttackSector(angle, sector),
  clearAttackSector: () => gameFacade.clearAttackSector(),
})

export function resetAttackResultStream(epoch = 0): void {
  attackResults.reset(epoch)
  actionExecutions.reset(epoch)
  gameFacade.clearDamageNumbers()
}

function toNumber(value: number | Long): number {
  if (typeof value === 'number') return value
  return value.toNumber()
}

function applyBatchEntries<T>(type: string, entries: readonly T[], applyEntry: (entry: T) => void): void {
  for (const entry of entries) {
    try {
      applyEntry(entry)
    } catch (error) {
      console.error(`[Handlers] Unable to apply ${type} batch entry`, { entry, error })
    }
  }
}

function clearClientWorldState(): void {
  chunkStream.reset(0)
  resetAttackResultStream()
  const gameStore = useGameStore()
  gameStore.setPlayerLeaveWorld()
  gameFacade.setPlayerEntityId(null)
  gameFacade.resetWorld()
  moveController.clear()
  worldAudioReceiver.reset()
  localAudioController.reset()
}

export function registerMessageHandlers(): void {
  const gameStore = useGameStore()
  void initializeAudio().catch((error: unknown) => console.error('[Audio] Catalog initialization failed', error))

  messageDispatcher.on('playerEnterWorld', (msg: proto.IS2C_PlayerEnterWorld) => {
    const constants = serverConstants.getSnapshot()
    if (!constants) {
      gameConnection.protocolError('World entry arrived before server constants')
      return
    }
    // Each entry is a fresh world, including teleports and future mine layers.
    // A preceding leave packet is not required and coordinates may be reused.
    clearClientWorldState()

    const { coordPerTile, chunkSize, tickRate } = constants
    const streamEpoch = msg.streamEpoch || 0
    chunkStream.reset(streamEpoch)
    resetAttackResultStream(streamEpoch)
    worldAudioReceiver.configure(streamEpoch, msg.audio)
    localAudioController.setListener(toNumber(msg.entityId!), worldAudioReceiver.hearing)

    console.log(`[Handlers] playerEnterWorld: coordPerTile=${coordPerTile}, chunkSize=${chunkSize}, streamEpoch=${streamEpoch}, tickRate=${tickRate}`)

    gameStore.setPlayerEnterWorld(
      toNumber(msg.entityId!),
      msg.name || '',
      streamEpoch,
    )
    gameStore.markPlayerEnterWorldBootstrap()

    // Set stream epoch for MoveController to validate incoming movement packets
    moveController.setStreamEpoch(streamEpoch)

    // Set player ID for command controller (camera target is deferred to objectSpawn
    // to avoid camera sitting at (0,0) before the player entity actually spawns)
    playerCommandController.setPlayerId(toNumber(msg.entityId!))

  })

  messageDispatcher.on('playerLeaveWorld', () => {
    clearClientWorldState()
  })

  messageDispatcher.on('attackResult', (msg: proto.IS2C_AttackResult) => {
    if (!attackResults.accept(msg)) return
    gameFacade.showDamageNumbers((msg.hits ?? []).map(hit => ({
      targetId: String(hit.targetId), damage: hit.damage ?? 0,
    })))
  })

  messageDispatcher.on('characterProfile', (msg: proto.IS2C_CharacterProfile) => {
    gameStore.setCharacterProfileSnapshot(msg)
  })

  messageDispatcher.on('playerStats', (msg: proto.IS2C_PlayerStats) => {
    if (!gameStore.worldParams || msg.streamEpoch !== gameStore.worldParams.streamEpoch) return
    console.log('[Handlers] playerStats:', {
      stamina: msg.stamina,
      staminaMax: msg.staminaMax,
      energy: msg.energy,
      energyMax: msg.energyMax,
      shp: msg.shp,
      hhp: msg.hhp,
      mhp: msg.mhp,
      isKnockedOut: msg.isKnockedOut,
    })
    gameStore.setPlayerStats(msg)
  })

  messageDispatcher.on('deathDialog', (msg: proto.IS2C_DeathDialog) => {
    gameStore.setDeathDialog(msg)
    if (gameStore.playerEntityId != null) {
      gameFacade.setObjectKnockedOutPose(gameStore.playerEntityId, true, 'transition', performance.now())
    }
  })

  messageDispatcher.on('fx', (msg: proto.IS2C_Fx) => {
    if (msg.fxKey !== 'exp_gain') {
      const epoch = gameStore.worldParams?.streamEpoch
      if (!gameStore.isInGame || !epoch || msg.streamEpoch !== epoch || !msg.fxKey || !msg.position ||
          !Number.isFinite(msg.position.x) || !Number.isFinite(msg.position.y)) return
      gameFacade.playWorldFx(msg.fxKey, msg.position.x!, msg.position.y!)
      return
    }
    const targetEntityId = gameStore.playerEntityId
    if (targetEntityId == null) return

    console.log('[Handlers] S2C_Fx received:', {
      fxKey: msg.fxKey,
      position: msg.position ? { x: msg.position.x, y: msg.position.y } : null
    })

    if (msg.fxKey) {
      gameFacade.playFx(targetEntityId, msg.fxKey)
      soundManager.playFeedback(msg.fxKey, targetEntityId)
    }
  })

  messageDispatcher.on('craftList', (msg: proto.IS2C_CraftList) => {
    console.log('[Handlers] craftList:', {
      recipes: msg.recipes?.length || 0,
    })
    gameStore.setCraftListSnapshot(msg)
  })

  messageDispatcher.on('buildList', (msg: proto.IS2C_BuildList) => {
    console.log('[Handlers] buildList:', {
      builds: msg.builds?.length || 0,
    })
    gameStore.setBuildListSnapshot(msg)
  })

  messageDispatcher.on('buildState', (msg: proto.IS2C_BuildState) => {
    console.log('[Handlers] buildState:', {
      entityId: msg.entityId,
      rows: msg.list?.length || 0,
    })
    gameStore.setBuildStateSnapshot(msg)
  })

  messageDispatcher.on('buildStateClosed', (msg: proto.IS2C_BuildStateClosed) => {
    console.log('[Handlers] buildStateClosed:', {
      entityId: msg.entityId,
    })
    gameStore.closeBuildStateWindowIfEntity(msg.entityId)
  })

  messageDispatcher.on('customWindow', msg => gameStore.setCustomWindow(msg))
  messageDispatcher.on('customWindowClosed', msg => gameStore.receiveCustomWindowClosed(msg))

  messageDispatcher.on('liftCarryState', (msg: proto.IS2C_LiftCarryState) => {
    console.log('[Handlers] liftCarryState:', {
      active: !!msg.active,
      entityId: msg.entityId,
    })
    gameStore.setLiftCarryState(msg)
  })

  messageDispatcher.on('actionList', (msg: proto.IS2C_ActionList) => {
    gameStore.setGameActionList(msg.actions || [])
  })

  messageDispatcher.on('actionStateChanged', (msg: proto.IS2C_ActionStateChanged) => {
    if (!actionExecutions.acceptState(msg, gameStore.gameActionsById)) return
    gameStore.setGameActionState(msg)
  })

  messageDispatcher.on('expGained', (msg: proto.IS2C_ExpGained) => {
    console.log('[Handlers] S2C_ExpGained received:', {
      entityId: toNumber(msg.entityId || 0),
      lp: toNumber(msg.lp || 0),
      nature: toNumber(msg.nature || 0),
      industry: toNumber(msg.industry || 0),
      combat: toNumber(msg.combat || 0),
    })

    const targetEntityId = toNumber(msg.entityId || 0)
    if (gameStore.playerEntityId == null || targetEntityId !== gameStore.playerEntityId) {
      return
    }

    gameStore.applyExpGained(msg)
  })

  messageDispatcher.on('movementMode', (msg: proto.IS2C_MovementMode) => {
    const entityId = toNumber(msg.entityId!)
    const movementMode = msg.movementMode || 0
    gameStore.setPlayerMoveMode(entityId, movementMode)
  })

  messageDispatcher.on('chunkLoad', (msg: proto.IS2C_ChunkLoad) => {
    if (msg.chunk) {
      const x = msg.chunk.coord?.x || 0
      const y = msg.chunk.coord?.y || 0
      const tiles = msg.chunk.tiles instanceof Uint8Array ? msg.chunk.tiles : new Uint8Array(msg.chunk.tiles || [])

      console.log(`[Handlers] chunkLoad: x=${x}, y=${y}, tiles.length=${tiles.length}`)

      const version = msg.chunk.version || 0
      const identity = chunkStream.accept(x, y, msg.streamEpoch, msg.eventSeq, version)
      if (!identity || msg.streamEpoch !== gameStore.worldParams?.streamEpoch) return
      gameStore.loadChunk(x, y, tiles, version)
      gameFacade.loadChunk(x, y, tiles, version, identity)
      gameStore.markBootstrapFirstChunkLoaded()
    }
  })

  messageDispatcher.on('chunkUnload', (msg: proto.IS2C_ChunkUnload) => {
    if (msg.coord) {
      const x = msg.coord.x || 0
      const y = msg.coord.y || 0
      const identity = chunkStream.accept(x, y, msg.streamEpoch, msg.eventSeq)
      if (!identity || msg.streamEpoch !== gameStore.worldParams?.streamEpoch) return
      console.log(`[Handlers] chunkUnload: x=${x}, y=${y}`)
      gameStore.unloadChunk(x, y)
      gameFacade.unloadChunk(x, y, identity)
    }
  })

  function handleObjectSpawn(msg: proto.IS2C_ObjectSpawn): void {
    if (msg.streamEpoch !== gameStore.worldParams?.streamEpoch) return
    const entityId = toNumber(msg.entityId!)
    const posX = msg.position?.position?.x || 0
    const posY = msg.position?.position?.y || 0
    const heading = msg.position?.position?.heading ?? 0
    if (!Number.isFinite(heading)) throw new Error('Invalid spawn heading')
    const resourcePath = msg.resourcePath || ''
    const displayName = msg.name || ''
    const nameColor = msg.nameColor || proto.NicknameColor.NICKNAME_COLOR_DEFAULT
    const carriedByEntityId = toNumber(msg.carriedByEntityId || 0)

    const characterVisual = msg.characterVisual ? decodeCharacterVisual(msg.characterVisual) : undefined
    const actionAnimation = msg.actionAnimation ? decodeActionAnimation(msg.actionAnimation) : undefined
    const combatTelegraph = msg.combatTelegraph ? decodeCombatTelegraph(msg.combatTelegraph) : undefined
    if (actionAnimation && actionAnimation.generation !== characterVisual?.generation) throw new Error('Spawn action animation incarnation mismatch')
    if (combatTelegraph && characterVisual && combatTelegraph.generation !== characterVisual.generation) throw new Error('Spawn combat telegraph incarnation mismatch')
    const existing = gameStore.entities.get(entityId)
    const sameIncarnation = characterVisual
      ? existing?.characterVisual?.generation === characterVisual.generation
      : combatTelegraph !== undefined && existing?.combatTelegraph?.generation === combatTelegraph.generation
    if (existing && sameIncarnation && existing.resourcePath === resourcePath && existing.typeId === (msg.typeId || 0)) {
      existing.position.heading = heading
      moveController.refreshHeading(entityId, heading)
      gameFacade.setObjectHeading(entityId, heading)
      if (characterVisual && gameStore.updateCharacterVisual(entityId, characterVisual)) applyCharacterVisual(entityId, characterVisual, 'snapshot')
      if (actionAnimation) {
        if (gameStore.updateActionAnimation(entityId, actionAnimation)) gameFacade.setActionAnimation(entityId, actionAnimation)
      } else {
        gameStore.clearActionAnimation(entityId)
        gameFacade.setActionAnimation(entityId, null)
      }
      if (combatTelegraph) {
        if (gameStore.updateCombatTelegraph(entityId, combatTelegraph)) gameFacade.setCombatTelegraph(entityId, combatTelegraph)
      } else {
        gameStore.clearCombatTelegraph(entityId)
        gameFacade.setCombatTelegraph(entityId, null)
      }
      // A respawn of a known entity still re-carries its name: apply it even
      // though the visual snapshot is unchanged.
      gameStore.updateEntityName(entityId, displayName, nameColor)
      gameFacade.setObjectNickname(entityId, displayName, nameColor)
      gameFacade.setObjectCarryVisualRelation(entityId, carriedByEntityId > 0 ? carriedByEntityId : null)
      return
    }

    // console.log(`[Handlers] objectSpawn: entityId=${entityId}, type=${msg.typeId}, resource="${resourcePath}", pos=(${posX}, ${posY}), playerEntityId=${gameStore.playerEntityId}`)

    const objectData = {
      entityId,
      typeId: msg.typeId || 0,
      resourcePath,
      characterVisual,
      actionAnimation,
      // A resource change can replace the view without changing incarnation.
      // Keep its accepted transition watermark instead of replaying a stale snapshot.
      combatTelegraph: combatTelegraph && existing?.combatTelegraph?.generation === combatTelegraph.generation &&
        !acceptCombatTelegraph(existing.combatTelegraph, combatTelegraph) ? existing.combatTelegraph : combatTelegraph,
      name: displayName,
      nameColor,
      position: { x: posX, y: posY, heading },
      size: {
        x: msg.position?.size?.x || 0,
        y: msg.position?.size?.y || 0,
      },
    }

    gameStore.spawnEntity(objectData)
    gameFacade.spawnObject(objectData)
    gameFacade.setObjectNickname(entityId, displayName, nameColor)
    if (characterVisual) applyCharacterVisual(entityId, characterVisual, 'snapshot')
    gameFacade.setObjectCarryVisualRelation(entityId, carriedByEntityId > 0 ? carriedByEntityId : null)

    // Initialize entity in MoveController for smooth movement
    moveController.initEntity(entityId, posX, posY, heading)

    // If this is the player entity, set camera target and position together
    // to avoid the camera being at (0,0) between playerEnterWorld and objectSpawn
    if (entityId === gameStore.playerEntityId) {
      console.log(`[Handlers] Player entity spawned: entityId=${entityId}, pos=(${posX}, ${posY})`)
      gameStore.updatePlayerPosition(objectData.position)
      gameFacade.setPlayerEntityId(entityId)
      gameFacade.setCamera(posX, posY)
      gameStore.markBootstrapPlayerSpawned()
    }
  }

  messageDispatcher.on('objectSpawn', handleObjectSpawn)
  messageDispatcher.on('objectSpawnBatch', (msg: proto.IS2C_ObjectSpawnBatch) => {
    applyBatchEntries('objectSpawn', msg.spawns || [], handleObjectSpawn)
  })

  function applyCharacterVisual(entityId: number, state: import('@/types/characterVisual').CharacterVisualState, mode: import('@/game/actors/lyingPresentation').LyingPresentationMode): void {
    // The owner's death fallback is terminal even if an earlier standing visual is still queued.
    const lying = state.isLying || (entityId === gameStore.playerEntityId && gameStore.deathDialog !== null)
    gameFacade.setObjectKnockedOutPose(entityId, lying, mode, performance.now())
    applyCharacterEquipment(entityId, state.equipment)
  }

  function applyCharacterEquipment(entityId: number, equipment: import('@/types/characterVisual').CharacterVisualState['equipment']): void {
    void gameFacade.setCharacterEquipment(entityId, equipment).catch((error: unknown) => {
      console.error('[Handlers] Unable to apply character equipment', { entityId, error })
      gameStore.pushMiniAlert({ reasonCode: 'CHARACTER_EQUIPMENT_LOAD_FAILED', severity: proto.AlertSeverity.ALERT_SEVERITY_WARNING, ttlMs: 5000 })
    })
  }

  messageDispatcher.on('characterVisual', (msg: proto.IS2C_CharacterVisual) => {
    if (!msg.state || msg.streamEpoch !== gameStore.worldParams?.streamEpoch) return
    const entityId = toNumber(msg.entityId || 0)
    const state = decodeCharacterVisual(msg.state)
    if (gameStore.updateCharacterVisual(entityId, state)) applyCharacterVisual(entityId, state, 'transition')
  })

  messageDispatcher.on('characterActionAnimation', (msg: proto.IS2C_CharacterActionAnimation) => {
    if (!msg.state || msg.streamEpoch !== gameStore.worldParams?.streamEpoch) return
    const entityId = toNumber(msg.entityId || 0)
    const state = decodeActionAnimation(msg.state)
    if (gameStore.updateActionAnimation(entityId, state)) gameFacade.setActionAnimation(entityId, state)
  })

  messageDispatcher.on('combatTelegraph', (msg: proto.IS2C_CombatTelegraph) => {
    const epoch = gameStore.worldParams?.streamEpoch
    if (!gameStore.isInGame || !epoch || msg.streamEpoch !== epoch || !msg.state) return
    const identity = decodeNonzeroUint64(msg.entityId)
    if (!identity) return
    const entityId = Number(identity)
    if (!Number.isSafeInteger(entityId)) return
    const state = decodeCombatTelegraph(msg.state)
    if (gameStore.updateCombatTelegraph(entityId, state)) gameFacade.setCombatTelegraph(entityId, state)
  })

  messageDispatcher.on('objectDespawn', (msg: proto.IS2C_ObjectDespawn) => {
    if (msg.streamEpoch !== gameStore.worldParams?.streamEpoch) return
    const entityId = toNumber(msg.entityId!)
    if (entityId === gameStore.playerEntityId) actionExecutions.reset(gameStore.worldParams?.streamEpoch)
    // console.log(`[Handlers] objectDespawn: entityId=${entityId}`)
    gameStore.despawnEntity(entityId)
    gameFacade.despawnObject(entityId)
    moveController.removeEntity(entityId)
  })

  function handleObjectMove(msg: proto.IS2C_ObjectMove): void {
    const entityId = toNumber(msg.entityId!)
    const carriedByEntityId = toNumber(msg.carriedByEntityId || 0)
    const previousCarrierId = gameFacade.getObjectCarryVisualCarrierId(entityId)

    if (!msg.movement) return

    const serverTimeMs = Number(msg.serverTimeMs || 0)
    const moveSeq = msg.moveSeq || 0
    const isTeleport = msg.isTeleport || false

    const x = msg.movement.position?.x || 0
    const y = msg.movement.position?.y || 0
    const heading = msg.movement.position?.heading ?? 0
    if (!Number.isFinite(heading)) throw new Error('Invalid movement heading')
    if (isTeleport && entityId === gameStore.playerEntityId) gameFacade.releaseKeyboardMovement()
    const vx = msg.movement.velocity?.x || 0
    const vy = msg.movement.velocity?.y || 0
    const isMoving = msg.movement.isMoving || false
    const moveMode = msg.movement.moveMode || 0

    // Log every objectMove packet for debugging
    if (DEBUG_MOVEMENT) {
      console.log(`[Handlers] IS2C_ObjectMove:`, {
        entityId,
        serverTimeMs,
        moveSeq,
        isTeleport,
        position: `(${x}, ${y})`,
        velocity: `(${vx}, ${vy})`,
        isMoving,
        moveMode,
        heading,
        timestamp: Date.now(),
      })
    }

    // When a carried object is dropped, server immediate-relocate moves can reuse move_seq=0.
    // Treat the carried->not-carried transition as a snap so the final authoritative drop position
    // is applied even if MoveController would otherwise reject the packet as out-of-order.
    const isCarryDropTransition = previousCarrierId != null && carriedByEntityId === 0
    const effectiveTeleport = isTeleport || isCarryDropTransition

    const movementAccepted = moveController.onObjectMove(
      entityId,
      serverTimeMs,
      moveSeq,
      effectiveTeleport,
      x, y,
      vx, vy,
      isMoving,
      moveMode,
      heading,
    )

    // Update carry visual relation after movement is accepted so clearing the carry visual
    // does not briefly reveal a stale logical object position.
    gameFacade.setObjectCarryVisualRelation(entityId, carriedByEntityId > 0 ? carriedByEntityId : null)

    // Update store with server data (source of truth)
    const movement: EntityMovement = {
      position: { x, y, heading },
      velocity: { x: vx, y: vy },
      moveMode,
      isMoving,
    }

    if (msg.movement.targetPosition) {
      movement.targetPosition = {
        x: msg.movement.targetPosition.x || 0,
        y: msg.movement.targetPosition.y || 0,
      }
    }

    gameStore.updateEntityMovement(entityId, movement)

    // Update player position in store if this is the player entity
    if (entityId === gameStore.playerEntityId) {
      gameStore.updatePlayerPosition(movement.position)

      // Stale packets must not start, replace, or end the target's one-shot ring.
      if (movementAccepted) {
        const target = movement.targetPosition
        if (effectiveTeleport) {
          gameFacade.hideMoveTargetMarker()
        } else if (isMoving && target) {
          gameFacade.showMoveTargetMarker(target.x, target.y)
        } else {
          gameFacade.endMoveTargetMarker()
        }
      }
    }
  }

  messageDispatcher.on('objectMove', handleObjectMove)
  messageDispatcher.on('objectMoveBatch', (msg: proto.IS2C_ObjectMoveBatch) => {
    applyBatchEntries('objectMove', msg.moves || [], handleObjectMove)
  })

  messageDispatcher.on('inventoryUpdate', (msg: proto.IS2C_InventoryUpdate) => {
    console.log('[Handlers] inventoryUpdate:', msg.updated?.length || 0, 'inventories')

    if (msg.updated) {
      for (const inventoryState of msg.updated) {
        console.log('[Handlers] Full inventory state:', {
          ref: inventoryState.ref,
          revision: inventoryState.revision,
          hasGrid: !!inventoryState.grid,
          hasEquipment: !!inventoryState.equipment,
          hasHand: !!inventoryState.hand,
          grid: inventoryState.grid,
          equipment: inventoryState.equipment,
          hand: inventoryState.hand
        })
        gameStore.updateInventory(inventoryState)
      }
    }
  })

  messageDispatcher.on('inventoryOpResult', (msg: proto.IS2C_InventoryOpResult) => {
    if (msg.updated) {
      for (const inventoryState of msg.updated) {
        gameStore.updateInventory(inventoryState)
      }
    }
    if (gameStore.completeQuickInventoryTransfer(msg.opId)) return

    if (!msg.success) {
      console.warn('[Handlers] inventoryOpResult FAILED:', {
        opId: msg.opId,
        error: msg.error,
        message: msg.message,
      })

      const message = (msg.message || '').trim()
      const errorCode = Number(msg.error || 0)
      const errorName = proto.ErrorCode[errorCode] || 'INVENTORY_OP_FAILED'
      const reasonCode = errorName === 'ERROR_CODE_NONE' ? 'INVENTORY_OP_FAILED' : errorName

      gameStore.pushMiniAlert({
        reasonCode,
        message: message || undefined,
        severity: proto.AlertSeverity.ALERT_SEVERITY_ERROR,
        ttlMs: 0,
      })
    } else {
      console.log('[Handlers] inventoryOpResult OK:', { msg: msg })
    }
  })

  messageDispatcher.on('containerOpened', (msg: proto.IS2C_ContainerOpened) => {
    console.log('[Handlers] containerOpened:', msg.state)
    if (msg.state) {
      gameStore.onContainerOpened(msg.state)
    }
  })

  messageDispatcher.on('containerClosed', (msg: proto.IS2C_ContainerClosed) => {
    console.log('[Handlers] containerClosed:', msg.ref)
    if (msg.ref) {
      gameStore.onContainerClosed(msg.ref)
    }
  })

  messageDispatcher.on('chat', (msg: proto.IS2C_ChatMessage) => {
    console.log('[Game] Chat message:', msg.fromName, msg.text, msg.channel)

    const channel = msg.channel || proto.ChatChannel.CHAT_CHANNEL_LOCAL
    const text = msg.text || ''

    // Add message to store
    gameStore.addChatMessage(msg.fromName || 'Unknown', text, channel)

    // Show a speech balloon over the sender for local chat
    if (channel === proto.ChatChannel.CHAT_CHANNEL_LOCAL) {
      const senderEntityId = toNumber(msg.fromEntityId || 0)
      if (senderEntityId > 0) {
        gameFacade.showChatBalloon(senderEntityId, text)
      }
    }
  })

  messageDispatcher.on('contextMenu', (msg: proto.IS2C_ContextMenu) => {
    console.log('[Handlers] contextMenu RAW:', {
      entityId: msg.entityId,
      actions: msg.actions,
      actionsCount: msg.actions?.length || 0,
    })

    if (!msg.entityId || !msg.actions || msg.actions.length === 0) {
      console.log('[Handlers] contextMenu ignored: empty payload')
      return
    }

    const normalizedActions = msg.actions.map((a) => ({
      actionId: a.actionId || '',
      title: a.title || a.actionId || '',
    })).filter((a) => a.actionId !== '')

    console.log('[Handlers] contextMenu NORMALIZED:', {
      entityId: toNumber(msg.entityId),
      actions: normalizedActions,
      actionsCount: normalizedActions.length,
    })

    gameStore.openContextMenu(
      toNumber(msg.entityId),
      normalizedActions,
    )
  })

  messageDispatcher.on('miniAlert', (msg: proto.IS2C_MiniAlert) => {
    const reasonCode = (msg.reasonCode || '').trim()
    if (!reasonCode) {
      return
    }
    gameStore.pushMiniAlert({
      reasonCode,
      message: msg.message || undefined,
      severity: msg.severity ?? proto.AlertSeverity.ALERT_SEVERITY_INFO,
      ttlMs: msg.ttlMs ? Number(msg.ttlMs) : 0,
    })
  })

  messageDispatcher.on('cyclicActionProgress', (msg: proto.IS2C_CyclicActionProgress) => {
    const totalTicks = Number(msg.totalTicks || 0)
    const elapsedTicks = Number(msg.elapsedTicks || 0)
    if (totalTicks <= 0) {
      gameStore.clearActionProgress()
      return
    }
    gameStore.setActionProgress(totalTicks, elapsedTicks)
  })

  messageDispatcher.on('cyclicActionFinished', (msg: proto.IS2C_CyclicActionFinished) => {
    actionExecutions.finish(msg)
    console.log('[Handlers] cyclicActionFinished:', {
      actionId: msg.actionId,
      targetEntityId: msg.targetEntityId,
      cycleIndex: msg.cycleIndex,
      result: msg.result,
      reasonCode: msg.reasonCode,
    })
    gameStore.clearActionProgress()
  })

  messageDispatcher.on('sound', (msg: proto.IS2C_Sound) => {
    worldAudioReceiver.legacy(msg)
  })

  messageDispatcher.on('soundBatch', (msg: proto.IS2C_SoundBatch) => {
    worldAudioReceiver.batch(msg)
  })

  messageDispatcher.on('error', (msg: proto.IS2C_Error) => {
    console.error('[Game] Server error:', msg.code, msg.message)
    const code = String(msg.code ?? '').trim()
    const message = (msg.message || '').trim()
    if (message) {
      gameStore.setLastServerErrorMessage(message)
    }
    gameStore.pushMiniAlert({
      reasonCode: code || message || 'SERVER_ERROR',
      message: message || undefined,
      severity: proto.AlertSeverity.ALERT_SEVERITY_ERROR,
      ttlMs: 0,
    })
  })

  messageDispatcher.on('warning', (msg: proto.IS2C_Warning) => {
    console.warn('[Game] Server warning:', msg.code, msg.message)
    const code = String(msg.code ?? '').trim()
    const message = (msg.message || '').trim()
    gameStore.pushMiniAlert({
      reasonCode: code || message || 'SERVER_WARNING',
      message: message || undefined,
      severity: proto.AlertSeverity.ALERT_SEVERITY_WARNING,
      ttlMs: 0,
    })
  })
}
