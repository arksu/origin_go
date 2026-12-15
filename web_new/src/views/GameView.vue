<script setup lang="ts">
import { ref, onMounted, onUnmounted, computed, watch, nextTick } from 'vue'
import { useRouter } from 'vue-router'
import { useGameStore } from '@/stores/gameStore'
import AppSpinner from '@/components/ui/AppSpinner.vue'
import AppButton from '@/components/ui/AppButton.vue'
import AppAlert from '@/components/ui/AppAlert.vue'
import ChatContainer from '@/components/ui/ChatContainer.vue'
import InventoryWindow from '@/components/ui/InventoryWindow.vue'
import EquipmentWindow from '@/components/ui/EquipmentWindow.vue'
import NestedInventoryWindow from '@/components/ui/NestedInventoryWindow.vue'
import CharacterSheetWindow from '@/components/ui/CharacterSheetWindow.vue'
import PlayerStatsWindow from '@/components/ui/PlayerStatsWindow.vue'
import CraftWindow from '@/components/ui/CraftWindow.vue'
import BuildWindow from '@/components/ui/BuildWindow.vue'
import BuildStateWindow from '@/components/ui/BuildStateWindow.vue'
import CustomWindow from '@/components/ui/CustomWindow.vue'
import HandOverlay from '@/components/ui/HandOverlay.vue'
import ContextMenu from '@/components/ui/ContextMenu.vue'
import ActionHourGlass from '@/components/ui/ActionHourGlass.vue'
import PlayerStatsBars from '@/components/ui/PlayerStatsBars.vue'
import MovementModePanel from '@/components/ui/MovementModePanel.vue'
import ActionsRail from '@/components/ui/ActionsRail.vue'
import { useActionPresentation } from '@/composables/useActionPresentation'
import ActionsMenu from '@/components/ui/ActionsMenu.vue'
import HotbarPlaceholder from '@/components/ui/HotbarPlaceholder.vue'
import DayTime from '@/components/ui/DayTime.vue'
import PortraitWarningBanner from '@/components/ui/PortraitWarningBanner.vue'
import MinimapWindow from '@/components/ui/MinimapWindow.vue'
import SettingsWindow from '@/components/ui/SettingsWindow.vue'
import KnockoutWindow from '@/components/ui/KnockoutWindow.vue'
import { sendChatMessage, sendOpenWindow, sendCloseWindow, sendStartBuild, sendBuildProgress, sendBuildTakeBack, sendActivateAction, sendCancelAction } from '@/network'
import { useInventoryOps } from '@/composables/useInventoryOps'
import { useInventoryDrag } from '@/composables/useInventoryDrag'
import InventoryDragOverlay from '@/components/ui/InventoryDragOverlay.vue'
import { useHotkeys } from '@/composables/useHotkeys'
import { useHotbarAssignments } from '@/composables/useHotbarAssignments'
import { useActionsPanel } from '@/composables/useActionsPanel'
import { useActorRenderSettings, type ActorRenderMode } from '@/composables/useActorRenderSettings'
import { useRenderDebugSettings } from '@/composables/useRenderDebugSettings'
import { useEconomyRendering } from '@/composables/useEconomyRendering'
import { config as appConfig } from '@/config'
import { DEFAULT_HOTKEYS, type HotkeyConfig } from '@/constants/hotkeys'
import { MINIMAP_SIZE } from '@/constants/minimap'
import { proto } from '@/network/proto/packets.js'
import { useAuthStore } from '@/stores/authStore'
import { HEARTH_RETURN_ACTION, type ActionId, type HotbarActionId } from '@/game/hud/actionCatalog'
import { cancelActiveActionOnEscape } from '@/game/hud/actionState'

const router = useRouter()
const gameStore = useGameStore()
const authStore = useAuthStore()
const { placeItemIntoBuild, quickTransferBuildItem } = useInventoryOps()
const { activeDrag } = useInventoryDrag()

const gameCanvas = ref<HTMLCanvasElement | null>(null)
const chatContainerRef = ref<InstanceType<typeof ChatContainer>>()
const canvasInitialized = ref(false)
const rendererInitializing = ref(true)
let gameFacade: typeof import('@/game').gameFacade
let connectToGame: typeof import('@/network').connectToGame
let disconnectFromGame: typeof import('@/network').disconnectFromGame
let canvasInitPromise: Promise<boolean> | null = null
let viewUnmounted = false
const navigatingAway = ref(false)
const showLoadingOverlay = ref(false)
const loadingOverlayFading = ref(false)
const showLoadingSlowHint = ref(false)
let overlayHideTimer: ReturnType<typeof setTimeout> | null = null
let loadingSlowHintTimer: ReturnType<typeof setTimeout> | null = null

const connectionState = computed(() => gameStore.connectionState)
const connectionError = computed(() => gameStore.connectionError)
const isConnecting = computed(() =>
  rendererInitializing.value || connectionState.value === 'connecting' || connectionState.value === 'authenticating'
)
const isConnected = computed(() => connectionState.value === 'connected')
const hasError = computed(() => connectionState.value === 'error')
const worldBootstrapState = computed(() => gameStore.worldBootstrapState)
const playerInventory = computed(() => {
  const inv = gameStore.getPlayerInventory()
  console.log('[GameView] playerInventory computed:', inv)
  return inv
})
const showInventory = computed(() => {
  const visible = gameStore.playerInventoryVisible
  const hasInventory = !!playerInventory.value
  const hasGrid = !!playerInventory.value?.grid
  console.log('[GameView] showInventory computed:', { visible, hasInventory, hasGrid, inventory: playerInventory.value })
  return visible && hasInventory && hasGrid
})

const openNestedInventoryWindows = computed(() => {
  const openWindows = Array.from(gameStore.openNestedInventories.keys()).filter(windowKey => 
    gameStore.openNestedInventories.get(windowKey)
  )
  console.log('[GameView] openNestedInventoryWindows computed:', {
    openWindows,
    totalOpenInventories: gameStore.openNestedInventories.size,
    allKeys: Array.from(gameStore.openNestedInventories.keys()),
    values: Array.from(gameStore.openNestedInventories.values())
  })
  return openWindows
})
const miniAlerts = computed(() => gameStore.miniAlerts)
const showCharacterSheet = computed(() => gameStore.characterSheetVisible)
const showPlayerStatsWindow = computed(() => gameStore.playerStatsWindowVisible)
const showCraftWindow = computed(() => gameStore.craftWindowVisible)
const showBuildWindow = computed(() => gameStore.buildWindowVisible)
const showBuildStateWindow = computed(() => gameStore.buildStateWindowVisible)
const currentBuildStateEntityId = computed(() => gameStore.buildStateEntityId)
const currentBuildStateName = computed(() => gameStore.buildStateName)
const currentBuildStateList = computed(() => gameStore.buildStateList)
const buildStateHandHasItem = computed(() => !!gameStore.handState?.item)
const liftCarryActive = computed(() => gameStore.liftCarryActive)
const liftCarriedEntityId = computed(() => gameStore.liftCarriedEntityId)
const liftCarriedResourcePath = computed(() => {
  const entityId = gameStore.liftCarriedEntityId
  if (!entityId) return ''
  return gameStore.entities.get(entityId)?.resourcePath || ''
})
const { isOpen: actionsMenuOpen, toggle: toggleActionsMenu, close: closeActionsMenu, select: selectActionsMenuAction, closeOnOutsidePointer } = useActionsPanel()
const playerEquipment = computed(() => gameStore.getPlayerEquipment())
const showEquipment = computed(() => {
  const visible = gameStore.playerEquipmentVisible
  const hasEquipment = !!playerEquipment.value?.equipment
  return visible && hasEquipment
})
const deathDialog = computed(() => gameStore.deathDialog)
const draggingActionId = ref<HotbarActionId | null>(null)
const touchDraggingActionId = ref<HotbarActionId | null>(null)
const touchDragX = ref(0)
const touchDragY = ref(0)
const touchHoverSlot = ref<number | null>(null)
const isPortrait = ref(false)
const isMobileDevice = ref(false)
const portraitWarningDismissed = ref(false)
const showSettingsWindow = ref(false)
const { mode: actorRenderMode, setMode: saveActorRenderMode } = useActorRenderSettings()
const { enabled: renderDebugEnabled, setEnabled: saveRenderDebugEnabled } = useRenderDebugSettings(appConfig.DEBUG)
const { enabled: economyRendering, setEnabled: saveEconomyRendering } = useEconomyRendering()

const PORTRAIT_WARNING_DISMISSED_KEY = 'hud_portrait_warning_dismissed_v1'

const accountId = computed(() => {
  const token = authStore.token || ''
  if (!token) {
    return ''
  }

  const payloadPart = token.split('.')[1]
  if (!payloadPart) {
    return ''
  }

  try {
    const base64 = payloadPart.replace(/-/g, '+').replace(/_/g, '/')
    const decoded = JSON.parse(atob(base64))
    if (typeof decoded?.sub === 'string' && decoded.sub.length > 0) {
      return decoded.sub
    }
  } catch {
    // no-op: fallback to anonymous storage key in composable
  }
  return ''
})

const { assignments: hotbarAssignments, assign: assignHotbarSlot, clear: clearHotbarSlot, get: getHotbarSlotAction } =
  useHotbarAssignments(accountId, computed(() => gameStore.characterId))

const showPortraitWarning = computed(() => isMobileDevice.value && isPortrait.value && !portraitWarningDismissed.value)
watch(
  [canvasInitialized, isConnected, worldBootstrapState, () => gameStore.worldParams, deathDialog, showLoadingOverlay,
    () => gameStore.playerStats.isKnockedOut, () => gameStore.playerStats.isLying],
  () => {
    gameFacade?.setKeyboardMovementEnabled(canvasInitialized.value && isConnected.value &&
      worldBootstrapState.value === 'ready' && !deathDialog.value && !showLoadingOverlay.value &&
      !gameStore.playerStats.isKnockedOut && !gameStore.playerStats.isLying)
  },
  { flush: 'sync' },
)
const touchDragLabel = computed(() => {
  const id = touchDraggingActionId.value
  if (!id) return ''
  return actionPresentation.presentation(id).label
})

function findBuildRecipeByKey(buildKey: string): proto.IBuildRecipeEntry | null {
  const normalized = buildKey.trim()
  if (!normalized) return null
  return gameStore.buildRecipes.find((recipe) => (recipe.buildKey || '') === normalized) || null
}

function syncBuildGhostFromStore(): void {
  if (!gameFacade || !canvasInitialized.value || !gameFacade.isInitialized?.()) {
    return
  }

  const armedBuildKey = (gameStore.armedBuildKey || '').trim()
  if (!armedBuildKey) {
    gameFacade.cancelBuildGhost?.()
    return
  }

  const build = findBuildRecipeByKey(armedBuildKey)
  if (!build) {
    gameStore.clearBuildPlacement()
    gameFacade.cancelBuildGhost?.()
    return
  }

  gameFacade.armBuildGhost?.({
    buildKey: armedBuildKey,
    objectKey: build.objectKey || '',
    objectResourcePath: build.objectResourcePath || '',
  })
}

function syncLiftGhostFromStore(): void {
  if (!gameFacade || !canvasInitialized.value || !gameFacade.isInitialized?.()) {
    return
  }

  if (gameStore.gameActionState.actionId !== 'lift_down' || gameStore.gameActionState.phase !== 'selecting' || !gameStore.liftCarryActive || !gameStore.liftCarriedEntityId) {
    gameFacade.cancelLiftGhost?.()
    return
  }

  gameFacade.armLiftGhost?.({
    entityId: gameStore.liftCarriedEntityId,
    resourcePath: gameStore.entities.get(gameStore.liftCarriedEntityId)?.resourcePath || '',
  })
}

async function initCanvas(): Promise<boolean> {
  if (canvasInitialized.value) return true
  if (!gameCanvas.value) {
    gameStore.setConnectionState('error', { code: 'RENDER_INIT_FAILED', message: 'Game canvas is unavailable' })
    rendererInitializing.value = false
    return false
  }

  rendererInitializing.value = true
  try {
    await gameFacade.init(gameCanvas.value)
    canvasInitialized.value = true
    gameFacade.setActionCursor(gameStore.gameActionState.cursor || '')

    gameFacade.onPlayerClick(({ screenX, screenY, worldX, worldY, button }: { screenX: number; screenY: number; worldX: number; worldY: number; button: number }) => {
      console.debug('[GameView] Click:', screenX, screenY, 'button=', button)

      if (button !== 0) {
        return false
      }

      if (gameStore.gameActionState.phase === 'selecting') {
        return false
      }

      const armedBuildKey = (gameStore.armedBuildKey || '').trim()
      if (!armedBuildKey) {
        return false
      }

      const ghostPos = gameFacade?.getBuildGhostWorldPosition?.()
      const targetPos = ghostPos || { x: worldX, y: worldY }

      sendStartBuild(armedBuildKey, {
        x: targetPos.x,
        y: targetPos.y,
      })
      gameStore.clearBuildPlacement()
      gameFacade?.cancelBuildGhost?.()
      return true
    })

    syncBuildGhostFromStore()
    syncLiftGhostFromStore()
    return true
  } catch (err) {
    console.error('[GameView] Failed to init canvas:', err)
    if (!viewUnmounted) {
      gameStore.setConnectionState('error', {
        code: 'RENDER_INIT_FAILED',
        message: err instanceof Error ? err.message : 'Failed to initialize game renderer',
      })
    }
    return false
  } finally {
    rendererInitializing.value = false
  }
}

async function ensureCanvasInitialized(): Promise<boolean> {
  if (canvasInitialized.value) return true
  if (canvasInitPromise) return canvasInitPromise

  canvasInitPromise = initCanvas()
  try {
    return await canvasInitPromise
  } finally {
    canvasInitPromise = null
  }
}

watch(() => gameStore.armedBuildKey, () => {
  syncBuildGhostFromStore()
})

watch(() => gameStore.buildRecipes, () => {
  syncBuildGhostFromStore()
})

watch(
  [liftCarryActive, liftCarriedEntityId, liftCarriedResourcePath, () => gameStore.gameActionState.actionId, () => gameStore.gameActionState.phase, () => gameStore.entities.size],
  () => {
    syncLiftGhostFromStore()
  }
)

watch(() => gameStore.gameActionState.cursor, (cursor) => {
  gameFacade?.setActionCursor(cursor || '')
})

watch(() => gameStore.gameActionState.phase, (phase) => {
  if (phase && phase !== 'idle' && gameStore.armedBuildKey) {
    gameStore.clearBuildPlacement()
    gameFacade?.cancelBuildGhost?.()
  }
})

function onDocumentPointerDown(event: PointerEvent): void {
  closeOnOutsidePointer(event.target)
}

watch([isConnected, worldBootstrapState], ([connected, bootstrap]) => {
  if (!connected) {
    if (overlayHideTimer) {
      clearTimeout(overlayHideTimer)
      overlayHideTimer = null
    }
    if (loadingSlowHintTimer) {
      clearTimeout(loadingSlowHintTimer)
      loadingSlowHintTimer = null
    }
    showLoadingOverlay.value = false
    loadingOverlayFading.value = false
    showLoadingSlowHint.value = false
    return
  }

  if (bootstrap !== 'ready') {
    if (overlayHideTimer) {
      clearTimeout(overlayHideTimer)
      overlayHideTimer = null
    }
    showLoadingOverlay.value = true
    loadingOverlayFading.value = false
    showLoadingSlowHint.value = false
    if (loadingSlowHintTimer) {
      clearTimeout(loadingSlowHintTimer)
    }
    loadingSlowHintTimer = setTimeout(() => {
      showLoadingSlowHint.value = true
    }, 4000)
    return
  }

  if (loadingSlowHintTimer) {
    clearTimeout(loadingSlowHintTimer)
    loadingSlowHintTimer = null
  }
  showLoadingSlowHint.value = false
  if (!showLoadingOverlay.value) return
  loadingOverlayFading.value = true
  overlayHideTimer = setTimeout(() => {
    showLoadingOverlay.value = false
    loadingOverlayFading.value = false
    overlayHideTimer = null
  }, 250)
})

watch(connectionState, (state) => {
  if (navigatingAway.value) return
  if (state !== 'error' && state !== 'disconnected') return

  const disconnectReason =
    gameStore.lastServerErrorMessage ||
    connectionError.value?.message ||
    'Disconnected from server'
  navigatingAway.value = true
  router.replace({ path: '/characters', query: { disconnectReason } })
})

function onMouseMove(e: MouseEvent) {
  gameStore.updateMousePos(e.clientX, e.clientY)
}

onMounted(async () => {
  document.addEventListener('pointerdown', onDocumentPointerDown)
  window.addEventListener('mousemove', onMouseMove)
  window.addEventListener('resize', onOrientationChange)
  window.matchMedia('(orientation: portrait)').addEventListener('change', onOrientationChange)
  portraitWarningDismissed.value = sessionStorage.getItem(PORTRAIT_WARNING_DISMISSED_KEY) === '1'
  onOrientationChange()

  if (!gameStore.wsToken) {
    router.push('/characters')
    return
  }

  const [gameModule, networkModule] = await Promise.all([
    import('@/game'),
    import('@/network')
  ])

  if (viewUnmounted) return

  gameFacade = gameModule.gameFacade
  connectToGame = networkModule.connectToGame
  disconnectFromGame = networkModule.disconnectFromGame
  gameFacade.setActorRenderSettings({ mode: actorRenderMode.value })
  gameFacade.setRenderDebugEnabled(renderDebugEnabled.value)
  gameFacade.setEconomyRendering(economyRendering.value)

  gameStore.clearLastServerErrorMessage()
  gameStore.startWorldBootstrap()
  await nextTick()
  if (viewUnmounted) return
  const rendererReady = await ensureCanvasInitialized()
  if (!rendererReady || viewUnmounted) return
  connectToGame(gameStore.wsToken)
})

onUnmounted(() => {
  document.removeEventListener('pointerdown', onDocumentPointerDown)
  viewUnmounted = true
  window.removeEventListener('mousemove', onMouseMove)
  window.removeEventListener('resize', onOrientationChange)
  window.matchMedia('(orientation: portrait)').removeEventListener('change', onOrientationChange)

  if (disconnectFromGame) {
    disconnectFromGame()
  }
  if (canvasInitPromise) {
    void canvasInitPromise.then(() => gameFacade?.destroy())
  } else {
    gameFacade?.destroy()
  }
  canvasInitialized.value = false
  if (overlayHideTimer) {
    clearTimeout(overlayHideTimer)
    overlayHideTimer = null
  }
  if (loadingSlowHintTimer) {
    clearTimeout(loadingSlowHintTimer)
    loadingSlowHintTimer = null
  }
  gameStore.reset()
})

function handleBack() {
  navigatingAway.value = true
  router.push('/characters')
}

function handleDeathDialogBack() {
  gameStore.clearDeathDialog()
  handleBack()
}

async function handleRetry() {
  if (gameStore.wsToken) {
    gameStore.startWorldBootstrap()
    if (!await ensureCanvasInitialized() || viewUnmounted) return
    connectToGame(gameStore.wsToken)
  }
}

function handleChatSend(text: string) {
  sendChatMessage(text)
}

function handleInventoryClose() {
  gameStore.setPlayerInventoryVisible(false)
}

function handleNestedInventoryClose(windowKey: string) {
  gameStore.closeNestedInventory(windowKey)
}

function handleCharacterSheetClose() {
  gameStore.setCharacterSheetVisible(false)
}

function handlePlayerStatsClose() {
  gameStore.setPlayerStatsWindowVisible(false)
}

function handleEquipmentClose() {
  gameStore.setPlayerEquipmentVisible(false)
}

function setActorRenderMode(mode: ActorRenderMode): void {
  saveActorRenderMode(mode)
  gameFacade?.setActorRenderSettings({ mode })
}

function setRenderDebugEnabled(enabled: boolean): void {
  saveRenderDebugEnabled(enabled)
  gameFacade?.setRenderDebugEnabled(enabled)
}

function setEconomyRendering(enabled: boolean): void {
  saveEconomyRendering(enabled)
  gameFacade?.setEconomyRendering(enabled)
}

function openCraftWindow() {
  if (gameStore.craftWindowVisible) return
  gameStore.setCraftWindowVisible(true)
  sendOpenWindow('craft')
}

function closeCraftWindow() {
  if (!gameStore.craftWindowVisible) return
  gameStore.setCraftWindowVisible(false)
  sendCloseWindow('craft')
}

function openBuildWindow() {
  if (gameStore.buildWindowVisible) return
  gameStore.setBuildWindowVisible(true)
  sendOpenWindow('build')
}

function closeBuildWindow() {
  if (!gameStore.buildWindowVisible) return
  gameStore.setBuildWindowVisible(false)
  gameFacade?.cancelBuildGhost?.()
  sendCloseWindow('build')
}

function handleBuildStateWindowClose() {
  gameStore.closeBuildStateWindow()
}

function handleBuildStateProgress(entityId: number) {
  sendBuildProgress(entityId)
}

function handleBuildStatePutFromHand(entityId: number) {
  placeItemIntoBuild(entityId)
}

function handleBuildStateTakeBack(entityId: number, slot: number) {
  sendBuildTakeBack(entityId, slot)
}

function handleBuildStateQuickTakeBack(entityId: number, slot: number) {
  quickTransferBuildItem(entityId, slot)
}

function toggleBuildWindow() {
  if (gameStore.buildWindowVisible) {
    closeBuildWindow()
    return
  }
  openBuildWindow()
}

function toggleCraftWindow() {
  if (gameStore.craftWindowVisible) {
    closeCraftWindow()
    return
  }
  openCraftWindow()
}

const actionPresentation = useActionPresentation()

function activateGameAction(actionId: string): boolean {
  return actionPresentation.activate(actionId, sendActivateAction)
}

function executeAction(actionId: HotbarActionId): void {
  if (actionId.startsWith('game:')) {
    activateGameAction(actionId.slice(5))
    return
  }
  switch (actionId) {
    case 'craft':
      toggleCraftWindow()
      return
    case 'build':
      toggleBuildWindow()
      return
    case 'stats':
      gameStore.togglePlayerStatsWindow()
      return
    case 'inventory':
      gameStore.togglePlayerInventory()
      return
    case 'equip':
      gameStore.togglePlayerEquipment()
      return
    case 'settings':
      showSettingsWindow.value = !showSettingsWindow.value
      return
    case 'actions':
      toggleActionsMenu()
      return
  }
}

function onActionsRailActivate(actionId: ActionId): void {
  executeAction(actionId)
}

function onGameActionActivate(actionId: string): void {
  selectActionsMenuAction(actionId, activateGameAction)
}

function onActionDragStart(actionId: HotbarActionId): void {
  draggingActionId.value = actionId
}

function onActionDragEnd(): void {
  draggingActionId.value = null
}

function onHotbarDrop(slotIndex: number, actionId: HotbarActionId): void {
  assignHotbarSlot(slotIndex, actionId)
  draggingActionId.value = null
  touchDraggingActionId.value = null
  touchHoverSlot.value = null
}

function onHotbarActivate(slotIndex: number): void {
  const actionId = getHotbarSlotAction(slotIndex)
  if (!actionId) {
    return
  }
  executeAction(actionId)
}

function onHotbarClear(slotIndex: number): void {
  clearHotbarSlot(slotIndex)
}

function updateTouchHoverSlot(clientX: number, clientY: number): void {
  const element = document.elementFromPoint(clientX, clientY) as HTMLElement | null
  if (!element) {
    touchHoverSlot.value = null
    return
  }
  const slotElement = element.closest('[data-hotbar-slot]') as HTMLElement | null
  if (!slotElement) {
    touchHoverSlot.value = null
    return
  }
  const raw = slotElement.getAttribute('data-hotbar-slot')
  const index = raw ? Number.parseInt(raw, 10) : Number.NaN
  if (Number.isNaN(index) || index < 0 || index > 9) {
    touchHoverSlot.value = null
    return
  }
  touchHoverSlot.value = index
}

function onTouchDragStart(payload: { actionId: HotbarActionId; pointerId: number; clientX: number; clientY: number }): void {
  void payload.pointerId
  touchDraggingActionId.value = payload.actionId
  draggingActionId.value = payload.actionId
  touchDragX.value = payload.clientX
  touchDragY.value = payload.clientY
  updateTouchHoverSlot(payload.clientX, payload.clientY)
}

function onTouchDragMove(payload: { pointerId: number; clientX: number; clientY: number }): void {
  void payload.pointerId
  if (!touchDraggingActionId.value) {
    return
  }
  touchDragX.value = payload.clientX
  touchDragY.value = payload.clientY
  updateTouchHoverSlot(payload.clientX, payload.clientY)
}

function onTouchDragEnd(payload: { pointerId: number; clientX: number; clientY: number }): void {
  void payload.pointerId
  touchDragX.value = payload.clientX
  touchDragY.value = payload.clientY
  updateTouchHoverSlot(payload.clientX, payload.clientY)

  if (touchDraggingActionId.value != null && touchHoverSlot.value != null) {
    assignHotbarSlot(touchHoverSlot.value, touchDraggingActionId.value)
  }

  touchDraggingActionId.value = null
  draggingActionId.value = null
  touchHoverSlot.value = null
}

function dismissPortraitWarning(): void {
  portraitWarningDismissed.value = true
  sessionStorage.setItem(PORTRAIT_WARNING_DISMISSED_KEY, '1')
}

function onOrientationChange(): void {
  const supportsTouch = navigator.maxTouchPoints > 0 || 'ontouchstart' in window
  const coarsePointer = window.matchMedia('(pointer: coarse)').matches
  const mobileUa = /Android|iPhone|iPad|iPod|Mobile/i.test(navigator.userAgent)

  isMobileDevice.value = supportsTouch && (coarsePointer || mobileUa)
  isPortrait.value = window.matchMedia('(orientation: portrait)').matches
}

function alertTypeForSeverity(severity: proto.AlertSeverity): 'error' | 'warning' | 'info' {
  switch (severity) {
    case proto.AlertSeverity.ALERT_SEVERITY_ERROR:
      return 'error'
    case proto.AlertSeverity.ALERT_SEVERITY_WARNING:
      return 'warning'
    default:
      return 'info'
  }
}

const hotbarNumberHotkeys: HotkeyConfig[] = Array.from({ length: 10 }, (_, index) => {
  const key = index === 9 ? '0' : String(index + 1)
  const slotIndex = index
  return {
    key,
    description: `Activate hotbar slot ${slotIndex + 1}`,
    action: () => {
      onHotbarActivate(slotIndex)
    },
  }
})

// Setup hotkeys
const hotkeys: HotkeyConfig[] = [...DEFAULT_HOTKEYS, ...hotbarNumberHotkeys].map(config => ({
  ...config,
  action: () => {
    switch (config.key) {
      case 'Enter':
        chatContainerRef.value?.focusChat()
        break
      case 'Escape':
        if (cancelActiveActionOnEscape(gameStore.gameActionState.phase, sendCancelAction)) {
          break
        }
        if (showSettingsWindow.value) {
          showSettingsWindow.value = false
          break
        }
        if ((gameStore.armedBuildKey || '').trim()) {
          gameStore.clearBuildPlacement()
          gameFacade?.cancelBuildGhost?.()
          break
        }
        if (actionsMenuOpen.value) {
          closeActionsMenu()
          break
        }
        chatContainerRef.value?.unfocusChat()
        gameStore.setPlayerInventoryVisible(false)
        gameStore.setPlayerEquipmentVisible(false)
        gameStore.setCharacterSheetVisible(false)
        gameStore.setPlayerStatsWindowVisible(false)
        closeCraftWindow()
        closeBuildWindow()
        gameStore.closeBuildStateWindow()
        gameStore.closeCustomWindow()
        gameStore.closeContextMenu()
        break
      case '/':
        if (config.modifiers?.includes('shift')) {
          chatContainerRef.value?.focusChatWithSlash()
        }
        break
      case 'tab':
      case 'i':
        gameStore.togglePlayerInventory()
        break
      case '`':
        setRenderDebugEnabled(!renderDebugEnabled.value)
        break
      case 'c':
        gameStore.toggleCharacterSheet()
        break
      case 'e':
        gameStore.togglePlayerEquipment()
        break
      case 'p':
        gameStore.togglePlayerStatsWindow()
        break
      case 'o':
        toggleCraftWindow()
        break
      case '1':
      case '2':
      case '3':
      case '4':
      case '5':
      case '6':
      case '7':
      case '8':
      case '9':
      case '0':
        config.action()
        break
      default:
        config.action()
    }
  }
}))

useHotkeys(hotkeys)
</script>

<template>
  <div class="game-view">
    <!-- Connecting state -->
    <div v-if="isConnecting" class="game-connecting">
      <AppSpinner size="lg" />
      <p class="game-connecting__text">
        {{ rendererInitializing ? 'Preparing game...' : connectionState === 'authenticating' ? 'Authenticating...' : 'Connecting...' }}
      </p>
    </div>

    <!-- Error state -->
    <div v-else-if="hasError" class="game-error">
      <AppAlert type="error">
        {{ connectionError?.message || 'Connection error' }}
      </AppAlert>
      <div class="game-error__actions">
        <AppButton @click="handleRetry">Retry</AppButton>
        <AppButton variant="secondary" @click="handleBack">Back</AppButton>
      </div>
    </div>

    <!-- Connected state -->
    <div v-show="isConnected" class="game-canvas-wrapper">
      <canvas ref="gameCanvas" class="game-canvas"></canvas>
      <div v-if="isConnected && gameStore.isInGame && !deathDialog && (gameStore.playerStats.isKnockedOut || gameStore.playerStats.isLying)" class="game-ko-window">
        <KnockoutWindow />
      </div>

      <div v-if="deathDialog" class="game-death-dialog-backdrop">
        <div class="game-death-dialog">
          <h2 class="game-death-dialog__title">{{ deathDialog.title }}</h2>
          <p class="game-death-dialog__message">{{ deathDialog.message }}</p>
          <AppButton @click="handleDeathDialogBack">Back to characters</AppButton>
        </div>
      </div>
      <div
        v-if="showLoadingOverlay"
        class="game-loading-overlay"
        :class="{ 'is-fading': loadingOverlayFading }"
      >
        <img src="/assets/img/origin_logo3.webp" alt="Origin logo" class="game-loading-overlay__logo">
        <AppSpinner size="lg" />
        <p class="game-loading-overlay__title">Loading world...</p>
        <p v-if="showLoadingSlowHint" class="game-loading-overlay__hint">Still loading, please wait...</p>
      </div>
      <div class="hud-root" :style="{ '--minimap-default-size': `${MINIMAP_SIZE}px` }">
        <MinimapWindow v-if="canvasInitialized && isConnected" class="hud-minimap" />
        <div class="hud-top-hotbar">
          <HotbarPlaceholder
            :assignments="hotbarAssignments"
            :dragging-action-id="draggingActionId"
            :touch-hover-slot="touchHoverSlot"
            @drop="onHotbarDrop"
            @clear="onHotbarClear"
            @activate="onHotbarActivate"
          />
          <DayTime />
        </div>

        <div class="hud-left-rail">
          <ActionsRail
            @activate="onActionsRailActivate"
            @drag-start="onActionDragStart"
            @drag-end="onActionDragEnd"
            @touch-drag-start="onTouchDragStart"
            @touch-drag-move="onTouchDragMove"
            @touch-drag-end="onTouchDragEnd"
          >
            <template #actions-menu>
              <ActionsMenu
                v-if="actionsMenuOpen"
                :actions="gameStore.gameActions"
                :active-action-id="gameStore.gameActionState.actionId || ''"
                :active-phase="gameStore.gameActionState.phase || 'idle'"
                @activate="onGameActionActivate"
                @drag-start="onActionDragStart"
                @drag-end="onActionDragEnd"
                @touch-drag-start="onTouchDragStart"
                @touch-drag-move="onTouchDragMove"
                @touch-drag-end="onTouchDragEnd"
              />
            </template>
          </ActionsRail>
          <AppButton variant="secondary" size="sm" class="hud-left-rail__exit-button" @click="handleBack">Exit</AppButton>
        </div>

        <div class="hud-bottom-row">
          <div class="hud-bottom-left-stats">
            <MovementModePanel />
            <PlayerStatsBars />
          </div>

          <div class="hud-bottom-center-alerts">
            <div v-if="miniAlerts.length > 0" class="game-mini-alerts">
              <AppAlert
                v-for="alert in miniAlerts"
                :key="alert.id"
                :type="alertTypeForSeverity(alert.severity)"
                class="game-mini-alert"
              >
                {{ alert.message }}
              </AppAlert>
            </div>
          </div>

          <div class="hud-bottom-right-chat">
            <ChatContainer ref="chatContainerRef" @send="handleChatSend" />
          </div>
        </div>

        <div v-if="showPortraitWarning" class="hud-portrait-warning">
          <PortraitWarningBanner @close="dismissPortraitWarning" />
        </div>

        <div
          v-if="touchDraggingActionId"
          class="hud-drag-ghost"
          :style="{ left: `${touchDragX}px`, top: `${touchDragY}px` }"
        >
          {{ touchDragLabel }}
        </div>
      </div>

      <ActionHourGlass v-if="!gameStore.playerStats.isLying || gameStore.gameActionState.actionId !== HEARTH_RETURN_ACTION" />
      <ContextMenu />
      <div v-if="showInventory" class="game-inventory">
        <InventoryWindow :inventory="playerInventory!" @close="handleInventoryClose" />
      </div>

      <div v-if="showEquipment" class="game-equipment">
        <EquipmentWindow :inventory="playerEquipment!" @close="handleEquipmentClose" />
      </div>

      <div v-if="showCharacterSheet" class="game-character-sheet">
        <CharacterSheetWindow @close="handleCharacterSheetClose" />
      </div>

      <div v-if="showPlayerStatsWindow" class="game-player-stats-window">
        <PlayerStatsWindow @close="handlePlayerStatsClose" />
      </div>

      <div v-if="showSettingsWindow" class="game-settings-window">
        <SettingsWindow
          :debug-enabled="renderDebugEnabled"
          :economy-rendering="economyRendering"
          :mode="actorRenderMode"
          @close="showSettingsWindow = false"
          @update-debug-enabled="setRenderDebugEnabled"
          @update-economy-rendering="setEconomyRendering"
          @update-mode="setActorRenderMode"
        />
      </div>

      <div v-if="showCraftWindow" class="game-craft-window">
        <CraftWindow @close="closeCraftWindow" />
      </div>

      <div v-if="showBuildWindow" class="game-build-window">
        <BuildWindow @close="closeBuildWindow" />
      </div>

      <div v-if="showBuildStateWindow" class="game-build-state-window">
        <BuildStateWindow
          :entity-id="currentBuildStateEntityId"
          :title="currentBuildStateName"
          :list="currentBuildStateList"
          :hand-has-item="buildStateHandHasItem"
          @close="handleBuildStateWindowClose"
          @progress="handleBuildStateProgress"
          @put-from-hand="handleBuildStatePutFromHand"
          @take-back="handleBuildStateTakeBack"
          @quick-take-back="handleBuildStateQuickTakeBack"
        />
      </div>
      
      <div v-if="gameStore.customWindow" class="game-custom-window">
        <CustomWindow
          :title="gameStore.customWindow.title"
          :fields="gameStore.customWindow.fields"
          @close="gameStore.closeCustomWindow"
        />
      </div>

      <!-- Nested inventory windows -->
      <div v-for="windowKey in openNestedInventoryWindows" :key="windowKey" class="game-nested-inventory">
        <NestedInventoryWindow 
          v-if="gameStore.getNestedInventoryData(windowKey)"
          :window-key="windowKey" 
          :inventory-state="gameStore.getNestedInventoryData(windowKey)!"
          @close="() => handleNestedInventoryClose(windowKey)" 
        />
      </div>

      <!-- Hand overlay (item following cursor) -->
      <HandOverlay v-if="!activeDrag" />
      <InventoryDragOverlay />
    </div>

    <!-- Disconnected state -->
    <div v-if="!isConnecting && !hasError && !isConnected" class="game-disconnected">
      <p>Disconnected from server</p>
      <AppButton @click="handleBack">Back to characters</AppButton>
    </div>
  </div>
</template>

<style scoped lang="scss">
.game-view {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  height: 100%;
  gap: 1rem;
}

.game-connecting {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 1rem;
  padding: 30px;
  border-radius: 18px;
  background: rgba(16, 96, 109, 0.65);
  box-shadow: 0 0 10px rgba(0, 0, 0, 0.7);

  &__text {
    color: #d5eeed;
    font-size: 1.125rem;
    font-weight: 500;
    letter-spacing: 0.3px;
    text-shadow: 0 1px 4px rgba(0, 0, 0, 0.35);
  }
}

.game-error {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 1rem;
  max-width: 400px;
  text-align: center;

  &__actions {
    display: flex;
    gap: 0.5rem;
  }
}

.game-canvas-wrapper {
  position: relative;
  width: 100%;
  height: 100%;
  overflow: hidden;
}

.game-canvas {
  display: block;
  width: 100%;
  height: 100%;
}

.game-loading-overlay {
  position: absolute;
  inset: 0;
  z-index: 400;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 12px;
  background: rgba(12, 20, 25, 0.68);
  backdrop-filter: blur(2px);
  transition: opacity 0.25s ease;
  opacity: 1;
  pointer-events: all;

  &.is-fading {
    opacity: 0;
    pointer-events: none;
  }

  &__logo {
    width: min(380px, 68vw);
    filter: drop-shadow(2px 11px 8px rgba(0, 0, 0, 0.8));
  }

  &__title {
    color: #d5eeed;
    font-size: 22px;
    letter-spacing: 0.5px;
  }

  &__hint {
    color: #b8cdd6;
    font-size: 15px;
  }
}

.hud-root {
  --minimap-size: var(--minimap-default-size);
  --minimap-top: calc(8px + env(safe-area-inset-top));
  position: absolute;
  inset: 0;
  z-index: 120;
  pointer-events: none;
}

.hud-minimap {
  position: absolute;
  top: var(--minimap-top);
  right: calc(8px + env(safe-area-inset-right));
}

.hud-top-hotbar {
  position: absolute;
  top: calc(8px + env(safe-area-inset-top));
  left: 50%;
  transform: translateX(-50%);
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
}

.hud-left-rail {
  position: absolute;
  top: calc(8px + env(safe-area-inset-top));
  left: calc(8px + env(safe-area-inset-left));
  display: flex;
  flex-direction: column;
  gap: 8px;
  pointer-events: auto;
}

.hud-left-rail__exit-button {
  width: 64px;
}

.hud-bottom-row {
  position: absolute;
  left: calc(8px + env(safe-area-inset-left));
  right: calc(8px + env(safe-area-inset-right));
  bottom: calc(8px + env(safe-area-inset-bottom));
  display: grid;
  grid-template-columns: minmax(220px, 28vw) minmax(220px, 1fr) minmax(280px, 32vw);
  gap: 12px;
  align-items: end;
}

.hud-bottom-left-stats {
  pointer-events: auto;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.hud-bottom-center-alerts {
  display: flex;
  justify-content: center;
  align-items: flex-end;
}

.hud-bottom-right-chat {
  pointer-events: auto;
  justify-self: end;
  width: min(360px, 100%);
}

.hud-bottom-right-chat :deep(.chat-history) {
  // Keep growing chat history below the minimap, even on short viewports.
  max-height: min(300px, max(0px, calc(100dvh - var(--minimap-top) - var(--minimap-size) - 100px - env(safe-area-inset-bottom))));
}

.hud-portrait-warning {
  position: absolute;
  left: 50%;
  top: 50%;
  transform: translate(-50%, -50%);
  pointer-events: auto;
}

.hud-drag-ghost {
  position: fixed;
  transform: translate(-50%, -50%);
  padding: 6px 10px;
  border: 1px solid rgba(92, 183, 231, 0.95);
  border-radius: 8px;
  background: rgba(17, 35, 47, 0.92);
  color: #d8edf8;
  font-size: 12px;
  font-weight: 700;
  letter-spacing: 0.03em;
  pointer-events: none;
}

.game-ko-window {
  position: absolute;
  inset: 0;
  z-index: 900;
  pointer-events: none;
}

.game-death-dialog-backdrop {
  position: absolute;
  inset: 0;
  z-index: 1000;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(7, 10, 14, 0.72);
  backdrop-filter: blur(2px);
}

.game-death-dialog {
  width: min(420px, calc(100% - 32px));
  padding: 22px 20px;
  border-radius: 14px;
  border: 1px solid rgba(255, 255, 255, 0.2);
  background: rgba(20, 24, 30, 0.95);
  box-shadow: 0 16px 34px rgba(0, 0, 0, 0.5);
  color: #e8edf2;
  text-align: center;
}

.game-death-dialog__title {
  margin: 0 0 8px;
  font-size: 24px;
  font-weight: 700;
}

.game-death-dialog__message {
  margin: 0 0 16px;
  font-size: 16px;
}

.game-mini-alerts {
  display: flex;
  flex-direction: column;
  gap: 8px;
  width: min(420px, 100%);
}

.game-mini-alert {
  text-align: center;
}

.game-inventory {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 200;
}

.game-nested-inventory {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 300;
}

.game-character-sheet {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 250;
}

.game-player-stats-window {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 255;
}

.game-settings-window {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 260;
}

.game-equipment {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 225;
}

.game-craft-window {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 260;
}

.game-build-window {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 261;
}

.game-build-state-window,
.game-custom-window {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 262;
}

.game-disconnected {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 1rem;
  color: #a0a0a0;
}

@media (max-width: 1024px) {
  .hud-root {
    --minimap-top: calc(66px + env(safe-area-inset-top));
  }
}

@media (max-height: 540px) {
  .hud-root {
    --minimap-size: clamp(96px, calc(100dvh - 240px), 160px);
  }
}

@media (max-width: 640px) and (min-height: 541px) {
  .hud-root {
    --minimap-size: 160px;
  }
}

@media (max-width: 900px) {
  .hud-bottom-row {
    grid-template-columns: minmax(180px, 32vw) minmax(180px, 1fr) minmax(220px, 38vw);
    gap: 8px;
  }

  .hud-left-rail__exit-button {
    width: 56px;
    min-height: 34px;
    font-size: 11px;
  }

  .hud-bottom-right-chat {
    width: min(300px, 100%);
  }
}

@media (max-width: 640px) {
  .hud-bottom-row {
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
  }

  .hud-bottom-center-alerts {
    grid-column: 1 / -1;
    grid-row: 1;
  }

  .hud-bottom-left-stats,
  .hud-bottom-right-chat {
    grid-row: 2;
  }
}

@media (orientation: landscape) and (pointer: coarse) {
  .hud-top-hotbar {
    top: max(4px, env(safe-area-inset-top));
  }

  .hud-left-rail {
    top: max(4px, env(safe-area-inset-top));
    left: max(4px, env(safe-area-inset-left));
    gap: 4px;
  }

  .hud-left-rail__exit-button {
    width: 46px;
    min-height: 26px;
    font-size: 10px;
    padding: 4px 6px;
  }

  .hud-bottom-row {
    left: env(safe-area-inset-left);
    right: 0;
    bottom: max(4px, env(safe-area-inset-bottom));
  }

  .hud-bottom-right-chat {
    justify-self: end;
    width: min(320px, 42vw);
  }
}
</style>
