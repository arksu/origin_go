import assert from 'node:assert/strict'
import { build } from 'esbuild'
import { compileScript, parse } from '@vue/compiler-sfc'
import { mkdtemp, mkdir, readFile, rm } from 'node:fs/promises'
import { dirname, join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { createRenderer, h, nextTick, provide, ref, ssrContextKey } from 'vue'
import { createPinia, setActivePinia } from 'pinia'

const rootDirectory = fileURLToPath(new URL('..', import.meta.url))
const temporaryRoot = join(rootDirectory, 'node_modules', '.tmp')
await mkdir(temporaryRoot, { recursive: true })
const directory = await mkdtemp(join(temporaryRoot, 'actions-'))
const outfile = join(directory, 'components.mjs')
await build({
  stdin: {
    contents: `export { default as ActionsMenu } from './src/components/ui/ActionsMenu.vue';
export { default as ActionIcon } from './src/components/ui/ActionIcon.vue';
export { default as KnockoutWindow } from './src/components/ui/KnockoutWindow.vue';
export { useActionCooldownStore } from './src/stores/actionCooldownStore.ts';
export { timeSync } from './src/network/TimeSync.ts';
export { default as Hotbar } from './src/components/ui/HotbarPlaceholder.vue';
export { useHotbarAssignments } from './src/composables/useHotbarAssignments.ts';
export { useActionsPanel } from './src/composables/useActionsPanel.ts';
export { useActionPresentation } from './src/composables/useActionPresentation.ts';
export { gameConnection, sendActivateAction } from './src/network/index.ts';
export { requestGameAction } from './src/game/hud/actionCatalog.ts';
export { useGameStore } from './src/stores/gameStore.ts';
export { setWorldParams } from './tests/serverConstantsFixture.ts';
export { proto } from './src/network/proto/packets.js';
export { actionCursorCss } from './src/game/cursorCatalog.ts';
export { cancelActiveActionOnEscape } from './src/game/hud/actionState.ts';
export { CursorManager } from './src/game/CursorManager.ts';
export { default as ActionHourGlass } from './src/components/ui/ActionHourGlass.vue';
export { gameFacade } from './src/game/GameFacade.ts';`,
    resolveDir: rootDirectory,
    sourcefile: 'actions-test.ts',
    loader: 'ts',
  },
  outfile,
  bundle: true,
  format: 'esm',
  platform: 'node',
  external: ['vue', 'pinia', 'three', 'three/*'],
  banner: { js: 'import { createRequire } from "node:module"; const require = createRequire(import.meta.url); globalThis.requestAnimationFrame = () => 0; globalThis.cancelAnimationFrame = () => {};' },
  loader: { '.png': 'dataurl' },
  define: { 'import.meta.env': '{}', '__APP_VERSION__': '"test"', '__BUILD_TIME__': '"test"', '__COMMIT_HASH__': '"test"' },
  alias: { '@': join(rootDirectory, 'src') },
  plugins: [{
    name: 'vue-inline-template',
    setup(pluginBuild) {
      pluginBuild.onLoad({ filter: /\.vue$/ }, async args => {
        const source = await readFile(args.path, 'utf8')
        const { descriptor } = parse(source, { filename: args.path })
        const script = compileScript(descriptor, { id: 'actions-test', inlineTemplate: true })
        return { contents: script.content, loader: 'ts', resolveDir: dirname(args.path) }
      })
    },
  }],
})

function withSsrContext(render) {
  return { setup() { provide(ssrContextKey, { modules: new Set() }); return render } }
}

function hostNode(type, text = '') {
  return {
    type, text, props: {}, children: [], parent: null,
    getBoundingClientRect: () => ({ left: 0, top: 0, right: 200, bottom: 40, width: 200, height: 40 }),
  }
}

const teleportTarget = hostNode('body')

const renderer = createRenderer({
  createElement: type => hostNode(type),
  createText: text => hostNode('#text', text),
  createComment: text => hostNode('#comment', text),
  setText: (node, text) => { node.text = text },
  setElementText: (node, text) => { node.children = [hostNode('#text', text)] },
  patchProp: (node, key, _oldValue, value) => { node.props[key] = value },
  insert: (node, parent, anchor = null) => {
    if (node.parent) node.parent.children.splice(node.parent.children.indexOf(node), 1)
    node.parent = parent
    const index = anchor ? parent.children.indexOf(anchor) : -1
    if (index < 0) parent.children.push(node)
    else parent.children.splice(index, 0, node)
  },
  remove: node => {
    if (node.parent) node.parent.children.splice(node.parent.children.indexOf(node), 1)
    node.parent = null
  },
  parentNode: node => node.parent,
  nextSibling: node => {
    if (!node.parent) return null
    return node.parent.children[node.parent.children.indexOf(node) + 1] || null
  },
  querySelector: selector => selector === 'body' ? teleportTarget : null,
})

function descendants(node, type) {
  return [node, ...node.children.flatMap(child => descendants(child, type))].filter(child => child.type === type)
}

function nodeText(node) {
  if (node.type === '#comment') return ''
  return node.text + node.children.map(nodeText).join('')
}

function tooltipNodes() {
  return descendants(teleportTarget, 'div')
    .filter(node => node.props.role === 'tooltip')
}

function tooltipTexts() {
  return tooltipNodes().map(nodeText).sort()
}

let gameStore
try {
  const { ActionsMenu, ActionIcon, KnockoutWindow, useActionCooldownStore, timeSync, Hotbar, useHotbarAssignments, useActionsPanel, useActionPresentation, gameConnection, sendActivateAction, requestGameAction, useGameStore, setWorldParams, proto, actionCursorCss, cancelActiveActionOnEscape, CursorManager, ActionHourGlass, gameFacade } = await import(pathToFileURL(outfile).href)
  setActivePinia(createPinia())
  gameStore = useGameStore()

  let cancels = 0
  let windowCloses = 0
  if (!cancelActiveActionOnEscape('approaching', () => { cancels++ })) windowCloses++
  assert.equal(cancels, 1)
  assert.equal(windowCloses, 0)
  if (!cancelActiveActionOnEscape('idle', () => { cancels++ })) windowCloses++
  assert.equal(cancels, 1)
  assert.equal(windowCloses, 1)

  const panel = useActionsPanel()
  panel.toggle()
  assert.equal(panel.isOpen.value, true)
  panel.closeOnOutsidePointer({ closest: () => ({}) })
  assert.equal(panel.isOpen.value, true)
  panel.closeOnOutsidePointer({ closest: () => null })
  assert.equal(panel.isOpen.value, false)
  panel.toggle()
  panel.toggle()
  assert.equal(panel.isOpen.value, false)

  const events = []
  const requests = []
  const sendAction = id => requests.push(id)
  const root = hostNode('root')
  const actions = [
    { id: 'lift', label: 'Lift', menuIcon: '/assets/cursor/lift.png' },
    { id: 'lift_down', label: 'Lift down', menuIcon: '/assets/cursor/lift_down.png' },
  ]
  gameStore.setGameActionList(actions)
  const cooldownStore = useActionCooldownStore()
  const actionApp = renderer.createApp(withSsrContext(() => h(ActionsMenu, {
    actions, activeActionId: 'lift', activePhase: 'selecting',
    onActivate: id => {
      events.push(['activate', id])
      panel.select(id, candidate => requestGameAction(candidate, actions, true, sendAction, cooldownStore.isCoolingDown))
    },
    onDragStart: id => events.push(['drag', id]),
    onTouchDragStart: payload => events.push(['touch', payload.actionId]),
    onTouchDragEnd: () => events.push(['touchEnd']),
  })))
  actionApp.mount(root)
  await nextTick()
  const buttons = descendants(root, 'button')
  assert.deepEqual(buttons.map(button => button.props['aria-label']), ['Lift', 'Lift down'])
  assert(buttons.every(button => button.props.type === 'button' && button.props['aria-disabled'] == null))
  assert.equal(buttons[0].props['aria-pressed'], true)
  assert(String(buttons[0].props.class).includes('actions-menu__action--active'))
  panel.toggle()
  buttons[0].props.onClick()
  assert.deepEqual(events.pop(), ['activate', 'lift'])
  assert.deepEqual(requests, ['lift'])
  assert.equal(panel.isOpen.value, false)
  panel.toggle()
  buttons[1].props.onClick()
  assert.deepEqual(events.pop(), ['activate', 'lift_down'])
  assert.deepEqual(requests, ['lift', 'lift_down'])
  assert.equal(panel.isOpen.value, false)
  gameStore.pushMiniAlert({ reasonCode: 'LIFT_NOT_CARRYING', severity: proto.AlertSeverity.ALERT_SEVERITY_WARNING, ttlMs: 3000 })
  assert.equal(gameStore.miniAlerts[0].reasonCode, 'LIFT_NOT_CARRYING')
  assert.equal(gameStore.miniAlerts[0].message, 'Lift Not Carrying')
  const transferred = new Map()
  buttons[0].props.onDragstart({ dataTransfer: { setData: (type, value) => transferred.set(type, value) } })
  assert.equal(transferred.get('application/x-origin-action-id'), 'game:lift')
  assert.deepEqual(events.pop(), ['drag', 'game:lift'])
  buttons[1].props.onDragstart({ dataTransfer: { setData: (type, value) => transferred.set(type, value) } })
  assert.equal(transferred.get('application/x-origin-action-id'), 'game:lift_down')
  assert.deepEqual(events.pop(), ['drag', 'game:lift_down'])
  buttons[0].props.onPointerdown({ pointerType: 'touch', pointerId: 9, clientX: 0, clientY: 0, currentTarget: { setPointerCapture() {} } })
  buttons[0].props.onPointermove({ pointerId: 9, clientX: 20, clientY: 0 })
  buttons[0].props.onPointerup({ pointerId: 9, clientX: 20, clientY: 0 })
  assert(events.some(event => event[0] === 'touch' && event[1] === 'game:lift'))
  assert(events.some(event => event[0] === 'touchEnd'))

  const storage = new Map([['hotbar_assignments_v1:account:7', JSON.stringify(['game:lift', 'game:retired', 'game:lift_down', null, null, null, null, null, null, null])]])
  globalThis.localStorage = {
    getItem: key => storage.get(key) || null,
    setItem: (key, value) => storage.set(key, value),
  }
  const assignments = useHotbarAssignments(ref('account'), ref(7))
  assert.equal(assignments.get(0), 'game:lift')
  assert.equal(assignments.get(1), 'game:retired')
  assert.equal(assignments.get(2), 'game:lift_down')
  assert.match(storage.get('hotbar_assignments_v1:account:7'), /game:retired/)
  assert.equal(requestGameAction('lift', actions, false, sendAction, cooldownStore.isCoolingDown), false)
  assert.equal(requestGameAction('retired', actions, true, sendAction, cooldownStore.isCoolingDown), false)

  const hotbarRoot = hostNode('root')
  const activated = []
  const drops = []
  const hotbarApp = renderer.createApp(withSsrContext(() => h(Hotbar, {
    assignments: assignments.assignments.value,
    onActivate: slot => {
      activated.push(slot)
      const id = assignments.get(slot)
      if (id?.startsWith('game:')) requestGameAction(id.slice(5), actions, true, sendAction, cooldownStore.isCoolingDown)
    },
    onDrop: (slot, id) => drops.push([slot, id]),
  })))
  hotbarApp.mount(hotbarRoot)
  await nextTick()
  const slots = descendants(hotbarRoot, 'button')
  assert.equal(descendants(slots[0], 'img')[0].props.src, '/assets/cursor/lift.png')
  assert.equal(descendants(slots[1], 'img').length, 0)
  slots[0].props.onClick()
  slots[1].props.onClick()
  slots[2].props.onClick()
  assert.deepEqual(activated, [0, 2])
  assert.deepEqual(requests, ['lift', 'lift_down', 'lift', 'lift_down'])
  assert.equal(requests[0], requests[2])
  assert.equal(requests[1], requests[3])
  slots[3].props.onDrop({ preventDefault() {}, dataTransfer: { getData: type => transferred.get(type) || '' } })
  assert.deepEqual(drops, [[3, 'game:lift_down']])

  assert.equal(actionCursorCss(''), 'default')
  assert.equal(actionCursorCss('unknown'), 'help')
  assert.match(actionCursorCss('dig'), /dig\.png/)
  assert.match(actionCursorCss('lift_down'), /lift_down\.png/)
  const canvas = { style: { cursor: '' } }
  const pixiEvents = { cursorStyles: { default: 'inherit', pointer: 'pointer' }, rootBoundary: { cursor: 'pointer' } }
  const cursor = new CursorManager()
  cursor.attach(canvas, pixiEvents)
  cursor.set('lift')
  assert.match(canvas.style.cursor, /lift\.png/)
  assert.match(pixiEvents.cursorStyles.pointer, /lift\.png/)
  cursor.set('unknown')
  assert.equal(pixiEvents.cursorStyles.pointer, 'help')
  cursor.detach()
  assert.equal(pixiEvents.cursorStyles.pointer, 'pointer')
  // All mounted icons share one RAF and derive their angle from server timestamps.
  let monotonicMs = 0
  let nextFrameId = 1
  const frames = new Map()
  const originalPerformance = globalThis.performance
  globalThis.performance = { now: () => monotonicMs }
  globalThis.requestAnimationFrame = callback => {
    const id = nextFrameId++
    frames.set(id, callback)
    return id
  }
  globalThis.cancelAnimationFrame = id => frames.delete(id)
  const advanceFrame = async ms => {
    monotonicMs = ms
    const callbacks = [...frames.values()]
    frames.clear()
    for (const callback of callbacks) callback(ms)
    await nextTick()
  }
  const overlays = root => descendants(root, 'span').filter(node => node.props.class === 'action-icon__cooldown')
  assignments.assign(4, 'game:lift')
  gameStore.setActionProgress(20, 10)
  gameStore.setGameActionState({ actionId: 'lift', phase: 'cooldown_wait', serverTimeMs: 10000,
    cooldowns: [{ actionId: 'lift', startedAtMs: 10000, expiresAtMs: 12000 }] })
  await nextTick()
  assert.deepEqual(gameStore.actionProgress, { total: 0, current: 0 })
  assert.equal(frames.size, 1)
  assert.equal(overlays(root).length, 1)
  assert.equal(overlays(hotbarRoot).length, 2)
  const beforeBlockedClicks = requests.length
  buttons[0].props.onClick()
  slots[0].props.onClick()
  assert.equal(requestGameAction('lift', actions, true, sendAction, cooldownStore.isCoolingDown), false)
  assert.equal(requests.length, beforeBlockedClicks)
  assert.equal(buttons[0].props['aria-disabled'], true)
  assert.equal(slots[0].props['aria-disabled'], true)
  // A cooldown does not disable assignment or clearing.
  buttons[0].props.onDragstart({ dataTransfer: { setData: (type, value) => transferred.set(type, value) } })
  assert.equal(transferred.get('application/x-origin-action-id'), 'game:lift')
  const lateRoot = hostNode('root')
  await advanceFrame(1000)
  const lateApp = renderer.createApp(withSsrContext(() => h(ActionIcon, { actionId: 'game:lift' })))
  lateApp.mount(lateRoot)
  await nextTick()
  for (const icon of [...overlays(root), ...overlays(hotbarRoot), ...overlays(lateRoot)]) {
    assert.match(icon.props.style.background, /0\.5turn/)
  }
  assert.equal(frames.size, 1)
  lateApp.unmount()
  assert.equal(frames.size, 1)
  // Closing/reopening a panel must not restart its cooldown.
  actionApp.unmount()
  await advanceFrame(1500)
  const reopenedRoot = hostNode('root')
  const reopenedApp = renderer.createApp(withSsrContext(() => h(ActionIcon, { actionId: 'game:lift' })))
  reopenedApp.mount(reopenedRoot)
  await nextTick()
  assert.match(overlays(reopenedRoot)[0].props.style.background, /0\.75turn/)
  // Input checks remain current while a hidden tab has not run its next frame.
  monotonicMs = 2000
  assert.equal(cooldownStore.isCoolingDown('lift'), false)
  await advanceFrame(2000)
  assert.equal(overlays(hotbarRoot).length, 0)
  assert.equal(overlays(reopenedRoot).length, 0)
  assert.equal(frames.size, 0)
  // A delayed snapshot uses elapsed time rather than restarting a full duration.
  gameStore.setGameActionState({ phase: 'idle', serverTimeMs: 11500,
    cooldowns: [{ actionId: 'lift', startedAtMs: 10000, expiresAtMs: 12000 }] })
  await nextTick()
  assert.match(overlays(reopenedRoot)[0].props.style.background, /0\.75turn/)
  assert.equal(frames.size, 1)
  // Initialized TimeSync wins over the packet fallback.
  const originalDateNow = Date.now
  Date.now = () => 50000
  timeSync.onPong(50000, 11750)
  await advanceFrame(2000)
  assert.equal(cooldownStore.progress('lift'), 0.875)
  Date.now = originalDateNow
  timeSync.reset()
  gameStore.reset()
  await nextTick()
  assert.equal(frames.size, 0)
  assert.equal(overlays(reopenedRoot).length, 0)
  reopenedApp.unmount()
  hotbarApp.unmount()

  // Both UI entry points immediately request the directional action through the shared activation path.
  setWorldParams(12, 100)
  gameStore.setConnectionState('connected')
  gameStore.setPlayerEnterWorld(1, 'Player', 7)
  const directionalActions = [
    { id: 'axe_sweep', label: 'Axe sweep', menuIcon: '/assets/cursor/atk.png', targetKind: 'direction', sector: { range: 18, sectorAngle: Math.PI / 2 } },
    { id: 'axe_strike', label: 'Axe strike', menuIcon: '/assets/cursor/atk.png', targetKind: 'direction', sector: { range: 18, sectorAngle: Math.PI / 2 } },
  ]
  gameStore.setGameActionList(directionalActions)
  const aimPresentation = useActionPresentation()
  const aimRequests = []
  const activateAim = id => aimPresentation.activate(id, candidate => aimRequests.push(candidate))
  const aimMenuRoot = hostNode('root')
  const aimMenuApp = renderer.createApp(withSsrContext(() => h(ActionsMenu, {
    actions: directionalActions, activeActionId: gameStore.gameActionState.actionId || '', activePhase: gameStore.gameActionState.phase || 'idle',
    onActivate: activateAim,
  })))
  aimMenuApp.mount(aimMenuRoot)
  await nextTick()
  descendants(aimMenuRoot, 'button')[0].props.onClick()
  assert.deepEqual(aimRequests, ['axe_sweep'])
  assert.equal(gameStore.gameActionState.phase, 'idle')
  const aimHotbarRoot = hostNode('root')
  const aimHotbarApp = renderer.createApp(withSsrContext(() => h(Hotbar, {
    assignments: ['game:axe_sweep', 'game:axe_strike', null, null, null, null, null, null, null, null],
    onActivate: slot => activateAim(directionalActions[slot].id),
  })))
  aimHotbarApp.mount(aimHotbarRoot)
  await nextTick()
  descendants(aimHotbarRoot, 'button')[1].props.onClick()
  assert.deepEqual(aimRequests, ['axe_sweep', 'axe_strike'])
  assert.equal(gameStore.gameActionState.phase, 'idle')
  aimMenuApp.unmount()
  aimHotbarApp.unmount()
  gameStore.reset()

  // Cooldown-blocked activation conveys only cancellation during Hearth return.
  const hearthId = 'travel_to_hearth_fire'
  const hearthIcon = '/assets/game/obj/hearth_fire/flame/frame_1.png'
  const hearthActions = [...actions, { id: hearthId, label: 'Travel to Hearth Fire', menuIcon: hearthIcon, targetKind: 'none' }]
  gameStore.setConnectionState('connected')
  gameStore.setPlayerEnterWorld(1, 'Player', 7)
  gameStore.setGameActionList(hearthActions)
  const hearthPresentation = useActionPresentation()
  const packets = []
  const originalSend = gameConnection.send
  const originalWindow = globalThis.window
  let longPressCallback = null
  gameConnection.send = packet => { packets.push(packet); return true }
  globalThis.window = {
    setTimeout(callback) { longPressCallback = callback; return 1 },
    clearTimeout() { longPressCallback = null },
  }
  const hearthMenuRoot = hostNode('root')
  const hearthMenuApp = renderer.createApp(withSsrContext(() => h(ActionsMenu, {
    actions: hearthActions, activeActionId: hearthId, activePhase: 'executing',
    onActivate: id => hearthPresentation.activate(id, sendActivateAction),
  })))
  const hearthSlots = ['game:lift', `game:${hearthId}`, 'game:retired', null, null, null, null, null, null, null]
  const cleared = []
  const hearthHotbarRoot = hostNode('root')
  const hearthHotbarApp = renderer.createApp(withSsrContext(() => h(Hotbar, {
    assignments: hearthSlots,
    onActivate: slot => hearthPresentation.activate(hearthSlots[slot].slice(5), sendActivateAction),
    onClear: slot => cleared.push(slot),
  })))
  const setHearthState = (actionId = hearthId, phase = 'executing') => {
    gameStore.setGameActionState({ actionId, phase, serverTimeMs: 10000,
      cooldowns: [
        { actionId: 'lift', startedAtMs: 10000, expiresAtMs: 16000 },
        { actionId: hearthId, startedAtMs: 10000, expiresAtMs: 16000 },
        { actionId: 'retired', startedAtMs: 10000, expiresAtMs: 16000 },
      ] })
  }
  const assertCancelOnly = () => {
    assert.equal(packets.length, 1)
    const packet = proto.ClientMessage.decode(proto.ClientMessage.encode(packets[0]).finish())
    assert.ok(packet.cancelAction)
    assert.equal(packet.activateAction, null)
    packets.length = 0
  }
  try {
    setHearthState()
    const serverState = gameStore.gameActionState
    hearthMenuApp.mount(hearthMenuRoot)
    hearthHotbarApp.mount(hearthHotbarRoot)
    await nextTick()
    const menuButtons = descendants(hearthMenuRoot, 'button')
    const hotbarButtons = descendants(hearthHotbarRoot, 'button')
    assert.equal(menuButtons[0].props['aria-disabled'], true)
    assert.equal(hotbarButtons[0].props['aria-disabled'], true)
    assert.equal(hearthPresentation.canActivate('game:lift'), false)
    assert.equal(hearthPresentation.presentation('game:lift').coolingDown, true)
    assert.deepEqual(packets, [], 'availability and rendering remain side-effect free')

    assert.equal(hearthPresentation.activate('lift', sendActivateAction), false)
    assertCancelOnly()
    menuButtons[0].props.onClick()
    assertCancelOnly()
    hotbarButtons[0].props.onClick()
    assertCancelOnly()
    const touch = { pointerType: 'touch', pointerId: 10, clientX: 0, clientY: 0, currentTarget: { setPointerCapture() {} } }
    menuButtons[0].props.onPointerdown(touch)
    menuButtons[0].props.onPointerup(touch)
    menuButtons[0].props.onClick()
    assertCancelOnly()
    hotbarButtons[0].props.onPointerdown(touch)
    hotbarButtons[0].props.onPointerup()
    hotbarButtons[0].props.onClick()
    assertCancelOnly()
    assert.equal(gameStore.gameActionState, serverState, 'cancellation and cooldown state remain server-owned')

    menuButtons[0].props.onDragstart({ dataTransfer: { setData() {} } })
    menuButtons[0].props.onDragend()
    menuButtons[0].props.onPointerdown(touch)
    menuButtons[0].props.onPointermove({ ...touch, clientX: 20 })
    menuButtons[0].props.onPointerup({ ...touch, clientX: 20 })
    menuButtons[0].props.onClick()
    hotbarButtons[0].props.onPointerenter({ ...touch, pointerType: 'mouse' })
    hotbarButtons[0].props.onPointerleave()
    hotbarButtons[0].props.onContextmenu({ preventDefault() {} })
    hotbarButtons[0].props.onPointerdown(touch)
    longPressCallback()
    hotbarButtons[0].props.onPointerup()
    hotbarButtons[0].props.onClick()
    assert.deepEqual(cleared, [0, 0])
    assert.deepEqual(packets, [], 'dragging, hovering and slot clearing are not activation attempts')

    assert.equal(hearthPresentation.activate(hearthId, sendActivateAction), false)
    hotbarButtons[1].props.onClick()
    hotbarButtons[2].props.onClick()
    assert.equal(hearthPresentation.activate('retired', sendActivateAction), false)
    gameStore.gameActionListLoaded = false
    assert.equal(hearthPresentation.activate('lift', sendActivateAction), false)
    gameStore.setGameActionList(hearthActions)
    for (const phase of ['idle', 'selecting', 'approaching', 'cooldown_wait']) {
      setHearthState(hearthId, phase)
      assert.equal(hearthPresentation.activate('lift', sendActivateAction), false)
    }
    setHearthState('lift_down')
    menuButtons[0].props.onClick()
    hotbarButtons[0].props.onClick()
    assert.deepEqual(packets, [], 'only another known action during executing Hearth return can cancel')
    setHearthState()
    assert.equal(hearthPresentation.activate('lift_down', sendActivateAction), true)
    assert.equal(packets.length, 1)
    assert.equal(packets[0].activateAction.actionId, 'lift_down')
    assert.equal(packets[0].cancelAction, undefined, 'unblocked attempts retain server-side interruption')
    packets.length = 0

    const ko = hostNode('root')
    const recovery = renderer.createApp(withSsrContext(() => h(KnockoutWindow)))
    const originalDocument = globalThis.document
    globalThis.document = { removeEventListener() {} }
    gameStore.setPlayerStats({ isKnockedOut: true, isLying: true, koUntilMs: 1 })
    gameStore.setGameActionState({ phase: 'idle', serverTimeMs: 10000 })
    recovery.mount(ko)
    try {
      await nextTick()
      assert.match(nodeText(ko), /Waiting for server confirmation/)
      assert.equal(descendants(ko, 'button').length, 0, 'local KO expiry does not unlock either action')
      gameStore.setPlayerStats({ isLying: true, canStandUp: false })
      await nextTick()
      assert.equal(descendants(ko, 'button').length, 2)
      assert.ok(descendants(ko, 'button').every(button => button.props.disabled), 'stun blocks both actions')
      gameStore.setPlayerStats({ isLying: true, canStandUp: true })
      await nextTick()
      const [stand, travel] = descendants(ko, 'button')
      assert.equal(nodeText(stand), 'Stand Up')
      assert.equal(nodeText(travel).trim(), 'Travel to Hearth Fire')
      assert.equal(descendants(travel, 'img')[0].props.src, hearthIcon)
      assert.equal(packets.length, 0, 'KO recovery never starts travel automatically')
      travel.props.onClick()
      assert.equal(packets.length, 1)
      assert.equal(proto.ClientMessage.decode(proto.ClientMessage.encode(packets.pop()).finish()).activateAction.actionId, hearthId)
      assert.equal(gameStore.playerStats.isLying, true)
      assert.equal(overlays(ko).length, 0, 'activation does not invent a cooldown')
      gameStore.setGameActionState({ actionId: hearthId, phase: 'executing', serverTimeMs: 11000 })
      gameStore.setActionProgress(50, 17)
      await nextTick()
      assert.equal(descendants(ko, 'progress')[0].props.value, 17)
      assert.equal(descendants(ko, 'progress')[0].props.max, 50)
      assert.equal(stand.props.disabled, false)
      travel.props.onClick()
      assert.equal(packets.length, 0, 'a second click cannot restart progress')
      gameStore.clearActionProgress()
      gameStore.setGameActionState({ phase: 'idle', serverTimeMs: 12000 })
      await nextTick()
      assert.equal(descendants(ko, 'progress').length, 0)
      assert.equal(gameStore.playerStats.isLying, true, 'cancellation keeps the recovery controls')
      travel.props.onClick()
      assert.equal(packets.pop().activateAction.actionId, hearthId)
      gameStore.setPlayerStats({ isLying: false })
      await nextTick()
      assert.equal(descendants(ko, 'button').length, 0, 'standing after success retires recovery controls')
      gameStore.setGameActionState({ phase: 'idle', serverTimeMs: 200000,
        cooldowns: [{ actionId: hearthId, startedAtMs: 20000, expiresAtMs: 380000 }] })
      gameStore.setPlayerStats({ isLying: true, canStandUp: true })
      await nextTick()
      const cooled = descendants(ko, 'button')[1]
      assert.equal(cooled.props['aria-disabled'], true)
      assert.match(cooled.props.title, /Cooldown 180 seconds/)
      assert.equal(overlays(ko)[0].props.style.background, overlays(hearthHotbarRoot)[0].props.style.background)
      assert.match(overlays(ko)[0].props.style.background, /0\.5turn/)
      cooled.props.onClick()
      assert.equal(packets.length, 0)
      assert.equal(frames.size, 1, 'one shared cooldown clock')
      gameStore.setPlayerStats({ isKnockedOut: true, isLying: true })
      await nextTick()
      assert.equal(descendants(ko, 'button').length, 0)
    } finally {
      recovery.unmount()
      if (originalDocument === undefined) delete globalThis.document
      else globalThis.document = originalDocument
    }
  } finally {
    hearthMenuApp.unmount()
    hearthHotbarApp.unmount()
    gameConnection.send = originalSend
    if (originalWindow === undefined) delete globalThis.window
    else globalThis.window = originalWindow
    gameStore.reset()
  }

  // Owner progress follows the rendered character, independently of the camera
  // center and action animation bounds. Only an active indicator owns a RAF.
  let overheadAnchor = { x: 410, y: 210 }
  let zoom = 1
  const originalAnchor = gameFacade.getObjectOverheadScreenPosition
  const originalZoom = gameFacade.getZoom
  gameFacade.getObjectOverheadScreenPosition = entityId => {
    assert.equal(entityId, 1)
    return overheadAnchor
  }
  gameFacade.getZoom = () => zoom
  const progressRoot = hostNode('root')
  const progressApp = renderer.createApp(withSsrContext(() => h(ActionHourGlass)))
  try {
    progressApp.mount(progressRoot)
    await nextTick()
    assert.equal(descendants(progressRoot, 'div').length, 0)
    assert.equal(frames.size, 0)
    gameStore.setPlayerEnterWorld(1, 'Player', 7)
    gameStore.setActionProgress(20, 5)
    await nextTick()
    const indicator = () => descendants(progressRoot, 'div').find(node => node.props.class === 'window-container')
    assert.deepEqual(indicator().props.style, { left: '410px', top: '211px' })
    assert.equal(descendants(progressRoot, 'div').find(node => node.props.class === 'bar').props.style.width, '25%')
    assert.equal(frames.size, 1)
    overheadAnchor = { x: 150, y: 300 }
    zoom = 2
    await advanceFrame(2200)
    assert.deepEqual(indicator().props.style, { left: '150px', top: '328px' })
    zoom = .5
    await advanceFrame(2300)
    assert.deepEqual(indicator().props.style, { left: '150px', top: '287.5px' })
    overheadAnchor = null
    await advanceFrame(2400)
    assert.equal(indicator(), undefined, 'culled or despawned player cannot leave a floating bar')
    gameStore.clearActionProgress()
    await nextTick()
    assert.equal(frames.size, 0)
    overheadAnchor = { x: 410, y: 210 }
    gameStore.setActionProgress(20, 10)
    await nextTick()
    assert.equal(frames.size, 1)
  } finally {
    progressApp.unmount()
    assert.equal(frames.size, 0)
    gameFacade.getObjectOverheadScreenPosition = originalAnchor
    gameFacade.getZoom = originalZoom
    gameStore.reset()
  }

  // Open tooltips follow the same session clock without pointer movement or another RAF.
  gameStore.setGameActionList(actions)
  const tooltipPresentation = useActionPresentation()
  const tooltipMenuActions = ref(actions)
  const tooltipAssignments = ref(['game:lift', null, null, null, 'game:lift', null, null, null, 'inventory', null])
  const draggingActionId = ref(null)
  const tooltipMenuRoot = hostNode('root')
  const tooltipHotbarRoot = hostNode('root')
  const tooltipMenuApp = renderer.createApp(withSsrContext(() => h(ActionsMenu, {
    actions: tooltipMenuActions.value, activeActionId: '', activePhase: 'idle',
  })))
  const tooltipHotbarApp = renderer.createApp(withSsrContext(() => h(Hotbar, {
    assignments: tooltipAssignments.value,
    draggingActionId: draggingActionId.value,
    onClear: slot => { tooltipAssignments.value[slot] = null },
  })))
  const pointer = {
    pointerType: 'mouse', clientX: 20, clientY: 30,
    currentTarget: {
      getBoundingClientRect: () => ({ left: 10, right: 50, top: 20, bottom: 60, width: 40, height: 40 }),
      setPointerCapture() {},
    },
  }
  tooltipMenuApp.mount(tooltipMenuRoot)
  tooltipHotbarApp.mount(tooltipHotbarRoot)
  await nextTick()
  const menuLift = descendants(tooltipMenuRoot, 'button')[0]
  const tooltipSlots = descendants(tooltipHotbarRoot, 'button')
  assert.equal(menuLift.props.title, undefined, 'custom tooltips must not leave a competing native title')
  menuLift.props.onPointerenter(pointer)
  tooltipSlots[0].props.onPointerenter(pointer)
  await nextTick()
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 1: Lift', 'Lift'])
  assert.equal(frames.size, 0)
  const tooltipClockStart = monotonicMs
  gameStore.setGameActionState({ phase: 'idle', serverTimeMs: 30000,
    cooldowns: [{ actionId: 'lift', startedAtMs: 30000, expiresAtMs: 53000 }] })
  await nextTick()
  assert.equal(cooldownStore.remainingMs('lift'), 23000)
  assert.equal(cooldownStore.remainingMs('unknown'), 0)
  assert.equal(tooltipPresentation.presentation('game:lift').cooldownRemainingSeconds, 23)
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 1: Lift\nCooldown 23 seconds', 'Lift\nCooldown 23 seconds'])
  assert.equal(menuLift.props['aria-label'], 'Lift')
  assert.equal(frames.size, 1)
  await advanceFrame(tooltipClockStart + 1)
  assert.equal(cooldownStore.remainingMs('lift'), 22999)
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 1: Lift\nCooldown 23 seconds', 'Lift\nCooldown 23 seconds'])
  await advanceFrame(tooltipClockStart + 1000)
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 1: Lift\nCooldown 22 seconds', 'Lift\nCooldown 22 seconds'])
  tooltipSlots[0].props.onPointerleave()
  tooltipSlots[4].props.onPointerenter(pointer)
  await nextTick()
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 5: Lift\nCooldown 22 seconds', 'Lift\nCooldown 22 seconds'])
  await advanceFrame(tooltipClockStart + 22000)
  assert.equal(cooldownStore.remainingMs('lift'), 1000)
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 5: Lift\nCooldown 1 second', 'Lift\nCooldown 1 second'])
  await advanceFrame(tooltipClockStart + 22999)
  assert.equal(cooldownStore.remainingMs('lift'), 1)
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 5: Lift\nCooldown 1 second', 'Lift\nCooldown 1 second'])
  await advanceFrame(tooltipClockStart + 23000)
  assert.equal(cooldownStore.remainingMs('lift'), 0)
  assert.equal(tooltipPresentation.presentation('game:lift').cooldownRemainingSeconds, 0)
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 5: Lift', 'Lift'])
  assert.equal(frames.size, 0)
  menuLift.props.onPointerleave()
  tooltipSlots[4].props.onPointerleave()
  await nextTick()
  assert.deepEqual(tooltipTexts(), [])

  // Keyboard focus has the same text, and blur removes both popups.
  menuLift.props.onFocus(pointer)
  tooltipSlots[4].props.onFocus(pointer)
  gameStore.setGameActionState({ phase: 'idle', serverTimeMs: 60000,
    cooldowns: [{ actionId: 'lift', startedAtMs: 60000, expiresAtMs: 61001 }] })
  await nextTick()
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 5: Lift\nCooldown 2 seconds', 'Lift\nCooldown 2 seconds'])
  cooldownStore.reset()
  await nextTick()
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 5: Lift', 'Lift'])
  assert.equal(frames.size, 0)
  gameStore.reset()
  await nextTick()
  assert.deepEqual(tooltipTexts(), [], 'session reset removes tooltips for unavailable gameplay actions')
  assert.equal(frames.size, 0)
  gameStore.setGameActionList(actions)
  await nextTick()
  menuLift.props.onBlur()
  tooltipSlots[4].props.onBlur()
  tooltipSlots[8].props.onFocus(pointer)
  await nextTick()
  assert.deepEqual(tooltipTexts(), ['Hotbar slot 9: Inventory'])
  assert.equal(tooltipPresentation.presentation('inventory').cooldownRemainingSeconds, 0)
  tooltipSlots[8].props.onBlur()
  menuLift.props.onPointerenter(pointer)
  await nextTick()
  menuLift.props.onDragstart({ dataTransfer: { setData() {} } })
  await nextTick()
  assert.deepEqual(tooltipTexts(), [])
  menuLift.props.onFocus(pointer)
  menuLift.props.onPointerdown({ ...pointer, pointerType: 'touch', pointerId: 42 })
  menuLift.props.onPointermove({ ...pointer, pointerType: 'touch', pointerId: 42, clientX: 40 })
  await nextTick()
  assert.deepEqual(tooltipTexts(), [], 'touch dragging also removes the menu tooltip')
  menuLift.props.onPointerup({ ...pointer, pointerType: 'touch', pointerId: 42, clientX: 40 })
  const tooltipOriginalWindow = globalThis.window
  const longPressTimers = new Map()
  const resizeListeners = new Set()
  globalThis.window = {
    innerWidth: 1024,
    innerHeight: 768,
    addEventListener: (event, callback) => { if (event === 'resize') resizeListeners.add(callback) },
    removeEventListener: (event, callback) => { if (event === 'resize') resizeListeners.delete(callback) },
    setTimeout: callback => { longPressTimers.set(1, callback); return 1 },
    clearTimeout: id => longPressTimers.delete(id),
  }
  try {
    const edgePointer = {
      ...pointer, clientX: 1020, clientY: 766,
      currentTarget: { getBoundingClientRect: () => ({ left: 1000, bottom: 766 }) },
    }
    menuLift.props.onPointerenter(edgePointer)
    tooltipSlots[4].props.onFocus(edgePointer)
    await nextTick()
    assert.equal(tooltipNodes().length, 2)
    for (const tooltip of tooltipNodes()) {
      assert.deepEqual(tooltip.props.style, { left: '820px', top: '724px' }, 'hover and focus tooltips fit inside the viewport')
    }
    assert.equal(resizeListeners.size, 2)
    globalThis.window.innerWidth = 640
    globalThis.window.innerHeight = 480
    for (const listener of resizeListeners) listener()
    await nextTick()
    for (const tooltip of tooltipNodes()) {
      assert.deepEqual(tooltip.props.style, { left: '436px', top: '436px' }, 'open tooltips follow viewport resize')
    }
    menuLift.props.onPointerleave()
    tooltipSlots[4].props.onBlur()
    await nextTick()
    assert.equal(resizeListeners.size, 0, 'removed tooltips release resize listeners')
    globalThis.window.innerWidth = 1024
    globalThis.window.innerHeight = 768
    const touchPointer = { ...pointer, pointerType: 'touch' }
    tooltipSlots[4].props.onPointerenter(touchPointer)
    await nextTick()
    assert.deepEqual(tooltipTexts(), [])
    tooltipSlots[4].props.onPointerdown(touchPointer)
    await nextTick()
    assert.deepEqual(tooltipTexts(), ['Hotbar slot 5: Lift'])
    assert.equal(longPressTimers.size, 1)
    tooltipSlots[4].props.onPointerup()
    await nextTick()
    assert.deepEqual(tooltipTexts(), [])
    assert.equal(longPressTimers.size, 0)
    tooltipSlots[4].props.onPointerdown(touchPointer)
    tooltipSlots[4].props.onPointercancel()
    await nextTick()
    assert.deepEqual(tooltipTexts(), [])
    assert.equal(longPressTimers.size, 0)
  } finally {
    if (tooltipOriginalWindow === undefined) delete globalThis.window
    else globalThis.window = tooltipOriginalWindow
  }
  menuLift.props.onPointerenter(pointer)
  tooltipSlots[0].props.onPointerenter(pointer)
  await nextTick()
  tooltipMenuActions.value = actions.slice(1)
  tooltipSlots[0].props.onContextmenu({ preventDefault() {} })
  await nextTick()
  assert.deepEqual(tooltipTexts(), [], 'removed actions and cleared slots cannot leave floating tooltips')
  tooltipSlots[4].props.onPointerenter(pointer)
  await nextTick()
  draggingActionId.value = 'game:lift'
  await nextTick()
  assert.deepEqual(tooltipTexts(), [])
  draggingActionId.value = null
  tooltipSlots[4].props.onFocus(pointer)
  await nextTick()
  tooltipHotbarApp.unmount()
  assert.deepEqual(tooltipTexts(), [], 'unmount removes teleported hotbar tooltips')
  descendants(tooltipMenuRoot, 'button')[0].props.onFocus(pointer)
  await nextTick()
  assert.deepEqual(tooltipTexts(), ['Lift down'])
  tooltipMenuApp.unmount()
  assert.deepEqual(tooltipTexts(), [], 'unmount removes teleported menu tooltips')
  assert.equal(frames.size, 0)
  gameStore.reset()

  globalThis.performance = originalPerformance
  delete globalThis.requestAnimationFrame
  delete globalThis.cancelAnimationFrame
  console.log('Action menu, activation, drag, hotbar, cursor, synchronized cooldown, live tooltip, and overhead progress tests passed')
} finally {
  gameStore?.reset()
  await rm(directory, { recursive: true, force: true })
}
