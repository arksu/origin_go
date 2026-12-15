/// <reference types="node" />
import assert from 'node:assert/strict'
import { test, beforeEach } from 'node:test'
import { createHash } from 'node:crypto'
import { readFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import { setWorldParams } from './serverConstantsFixture'

beforeEach(() => setWorldParams(32, 128))
import { createPinia, setActivePinia } from 'pinia'
import { AnimationClip, Bone, BoxGeometry, Group, Mesh, MeshStandardMaterial, ShaderMaterial, Vector3, VectorKeyframeTrack } from 'three'
import type { ActorBundle } from '../src/game/actors/ActorAssetCache'
import type { ActorManifest } from '../src/game/actors/ActorAssetCatalog'
import { proto } from '../src/network/proto/packets.js'
import { decodeCharacterVisual } from '../src/types/characterVisual'
import { useGameStore } from '../src/stores/gameStore'
import { ActorInstance } from '../src/game/actors/ActorInstance'
import { ActorArmLayers } from '../src/game/actors/ActorArmLayers'
import { ActorSockets } from '../src/game/actors/ActorSockets'
import { ACTOR_RENDER, COMMONER_ASSET_ID, DEFAULT_ACTOR_RENDER_SETTINGS, resolveActorRenderSettings } from '../src/game/actors/config'
import { actorYawForScreenAngle, screenFacingAngle, screenFacingAngleFromDisplacement } from '../src/game/actors/facing'
import { ACTOR_RENDER_MODE_STORAGE_KEY, loadActorRenderMode, persistActorRenderMode } from '../src/composables/useActorRenderSettings'
import { RENDER_DEBUG_STORAGE_KEY, loadRenderDebugEnabled, persistRenderDebugEnabled } from '../src/composables/useRenderDebugSettings'
import type { ActionAnimationDefinition } from '../src/types/actionAnimationDefs'
import type { EquipmentDefinition } from '../src/game/actors/equipment'
import { Container, DOMAdapter, Sprite, Texture } from 'pixi.js'
import { ShallowWaterVisual } from '../src/game/actors/ShallowWaterVisual'
import { SHALLOW_WATER } from '../src/game/actors/shallowWaterConfig'
import { ObjectView } from '../src/game/ObjectView'
import { ResourceLoader, type LayerDef, type ResourceDef } from '../src/game/ResourceLoader'
import type { ActorRenderer } from '../src/game/actors/ActorRenderer'
import { ObjectManager } from '../src/game/ObjectManager'

test('waterline reverses smoothly and clears unknown terrain without destroying the shared texture', () => {
  const effect = new ShallowWaterVisual([Texture.EMPTY])
  const halfwayMs = SHALLOW_WATER.transitionMs / 2
  const reverseMs = halfwayMs + SHALLOW_WATER.transitionMs / 4
  const submergedMs = reverseMs + SHALLOW_WATER.transitionMs
  effect.update(false, false, 0, 0)
  effect.update(true, true, .1, halfwayMs)
  assert.equal(effect.immersionPx, Math.round(SHALLOW_WATER.immersionPx / 2))
  const partialAlpha = effect.sprite.alpha
  effect.update(false, false, 0, reverseMs)
  assert.ok(effect.immersionPx > 0 && effect.immersionPx < SHALLOW_WATER.immersionPx / 2)
  assert.ok(effect.sprite.alpha < partialAlpha)
  effect.update(true, false, 0, submergedMs)
  assert.equal(effect.immersionPx, SHALLOW_WATER.immersionPx)
  assert.equal(effect.sprite.eventMode, 'none')
  effect.update(false, false, 0, submergedMs + 1, true)
  assert.equal(effect.immersionPx, 0)
  assert.equal(effect.sprite.visible, false)
  effect.sprite.destroy()
  assert.equal(Texture.EMPTY.destroyed, false)
})

test('idle ripples settle without advancing their distance phase or moving the waterline', () => {
  const effect = new ShallowWaterVisual([Texture.EMPTY])
  effect.update(true, true, 0, 0)
  effect.update(true, true, SHALLOW_WATER.pulseDistanceTiles / 4, 300)
  assert.ok(effect.sprite.width > SHALLOW_WATER.rippleWidth)
  effect.update(true, false, 0, 600)
  assert.equal(effect.sprite.width, SHALLOW_WATER.rippleWidth)
  assert.equal(effect.sprite.height, SHALLOW_WATER.rippleHeight)
  assert.equal(effect.sprite.alpha, SHALLOW_WATER.idleAlpha)
  assert.equal(effect.sprite.y, 0)
  effect.update(true, false, 0, 1600)
  assert.equal(effect.sprite.alpha, SHALLOW_WATER.idleAlpha)
  effect.sprite.destroy()
})

test('ripple frames advance at 5 FPS while stationary, loop, and reset without destroying shared textures', () => {
  const textures = Array.from({ length: 5 }, () => new Texture({ source: Texture.EMPTY.source }))
  const effect = new ShallowWaterVisual(textures)
  for (const [nowMs, frameIndex] of [[0, 0], [199, 0], [200, 1], [399, 1], [400, 2], [600, 3], [800, 4], [999, 4], [1000, 0]] as const) {
    effect.update(true, false, 0, nowMs)
    assert.equal(effect.sprite.texture, textures[frameIndex], `Frame at ${nowMs}ms`)
  }
  effect.update(false, false, 0, 1001, true)
  assert.equal(effect.sprite.texture, textures[0])
  assert.equal(effect.sprite.visible, false)
  effect.sprite.destroy()
  assert.ok(textures.every(texture => !texture.destroyed))
  for (const texture of textures) texture.destroy()
})

function visual(revision: string, generation = '0:4294967297') {
  return decodeCharacterVisual(proto.CharacterVisualState.fromObject({ generation, revision,
    equipment: [{ slot: proto.EquipSlot.EQUIP_SLOT_RIGHT_HAND, visualKey: 'stone_axe' }],
  }))
}

test('public snapshot round-trips uint64 and rejects malformed slots, keys and revisions', () => {
  const state = proto.CharacterVisualState.fromObject({ generation: '0:4294967297', revision: '18446744073709551615',
    equipment: [{ slot: 6, visualKey: 'stone_axe' }, { slot: 7, visualKey: 'stone_axe' }],
  })
  const decoded = decodeCharacterVisual(proto.CharacterVisualState.decode(proto.CharacterVisualState.encode(state).finish()))
  assert.equal(decoded.revision, '18446744073709551615')
  assert.deepEqual(decoded.equipment.map((item) => item.slot), ['left_hand', 'right_hand'])
  assert.throws(() => decodeCharacterVisual({ ...state, revision: Number.MAX_SAFE_INTEGER + 1 }))
  assert.throws(() => decodeCharacterVisual({ ...state, generation: 'invalid' }))
  assert.throws(() => decodeCharacterVisual({ ...state, equipment: [{ slot: 0, visualKey: 'axe' }] }))
  assert.throws(() => decodeCharacterVisual({ ...state, equipment: [{ slot: 7, visualKey: '../../axe' }] }))
  assert.throws(() => decodeCharacterVisual({ ...state, equipment: [{ slot: 7, visualKey: 'axe' }, { slot: 7, visualKey: 'sword' }] }))
})

test('actor render settings expose validated local and remote update rates', () => {
  assert.deepEqual(DEFAULT_ACTOR_RENDER_SETTINGS, {
    mode: 'hybrid3d',
    localAnimationFps: 60,
    remoteAnimationFps: 20,
    turnDurationMs: 500,
    renderStationaryChangesImmediately: true,
  })
  assert.deepEqual(resolveActorRenderSettings({ remoteAnimationFps: 12 }), {
    mode: 'hybrid3d',
    localAnimationFps: 60,
    remoteAnimationFps: 12,
    turnDurationMs: 500,
    renderStationaryChangesImmediately: true,
  })
  assert.throws(() => resolveActorRenderSettings({ localAnimationFps: 0 }))
  assert.throws(() => resolveActorRenderSettings({ mode: 'sprite8' as 'hybrid3d' }))
  assert.throws(() => resolveActorRenderSettings({ turnDurationMs: 0 }))
  assert.throws(() => resolveActorRenderSettings({ renderStationaryChangesImmediately: 'yes' as unknown as boolean }))
})

test('actor render mode preference persists only supported values', () => {
  const values = new Map<string, string>()
  const storage = {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => values.set(key, value),
  }

  assert.equal(loadActorRenderMode(storage), 'hybrid3d')
  values.set(ACTOR_RENDER_MODE_STORAGE_KEY, 'baked8')
  assert.equal(loadActorRenderMode(storage), 'baked8')
  values.set(ACTOR_RENDER_MODE_STORAGE_KEY, 'unsupported')
  assert.equal(loadActorRenderMode(storage), 'hybrid3d')
  persistActorRenderMode('hybrid3d', storage)
  assert.equal(values.get(ACTOR_RENDER_MODE_STORAGE_KEY), 'hybrid3d')
  assert.equal(loadActorRenderMode(null), 'hybrid3d')
  assert.doesNotThrow(() => persistActorRenderMode('baked8', null))
})

test('render debug preference persists only strict boolean values', () => {
  const values = new Map<string, string>()
  const storage = {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => values.set(key, value),
  }

  assert.equal(loadRenderDebugEnabled(storage), false)
  values.set(RENDER_DEBUG_STORAGE_KEY, 'true')
  assert.equal(loadRenderDebugEnabled(storage), true)
  values.set(RENDER_DEBUG_STORAGE_KEY, 'false')
  assert.equal(loadRenderDebugEnabled(storage, true), false)
  values.set(RENDER_DEBUG_STORAGE_KEY, 'enabled')
  assert.equal(loadRenderDebugEnabled(storage, true), true)
  persistRenderDebugEnabled(true, storage)
  assert.equal(values.get(RENDER_DEBUG_STORAGE_KEY), 'true')
  assert.equal(loadRenderDebugEnabled(null), false)
  assert.doesNotThrow(() => persistRenderDebugEnabled(false, null))
})

test('store accepts only a newer revision of the current incarnation and cannot resurrect despawned actors', () => {
  setActivePinia(createPinia())
  const store = useGameStore()
  const original = visual('9007199254740992')
  assert.equal(store.updateCharacterVisual(101, original), false)
  const entity = { entityId: 101, typeId: 1, resourcePath: 'player', position: { x: 10, y: 20 }, size: { x: 4, y: 4 }, characterVisual: original }
  store.spawnEntity(entity)
  const canonical = store.entities.get(101)
  assert.equal(store.updateCharacterVisual(101, original), false)
  assert.equal(store.updateCharacterVisual(101, visual('9007199254740991')), false)
  assert.equal(store.updateCharacterVisual(101, visual('9007199254740993')), true)
  assert.equal(store.entities.get(101), canonical, 'equipment must not replace the entity or movement state')
  assert.equal(canonical!.characterVisual!.revision, '9007199254740993')
  assert.equal(store.updateCharacterVisual(101, visual('9007199254740994', '1:4294967297')), false)
  store.despawnEntity(101)
  assert.equal(store.updateCharacterVisual(101, visual('9007199254740994')), false)
  store.spawnEntity({ ...entity, characterVisual: visual('1', '0:8589934593') })
  assert.equal(store.updateCharacterVisual(101, visual('9007199254740995')), false)
  store.setPlayerLeaveWorld()
  assert.equal(store.updateCharacterVisual(101, visual('2', '0:8589934593')), false)
})

test('paired skeleton sprites share their abdomen anchor and culling includes the full unloaded canvas', () => {
  for (const resourcePath of ['player_skeleton', 'player_skeleton_without_skull']) {
    const resource = ResourceLoader.getResourceDef(resourcePath)!
    assert.equal(resource.actor3d, undefined)
    assert.deepEqual(resource.size, [85, 85])
    assert.deepEqual(resource.offset, [43, 37])
    assert.equal(resource.layers[0]!.interactive, true)
    assert.equal(resource.layers[1]!.shadow, true)
    assert.equal(resource.layers[1]!.interactive, undefined)
    const position = ResourceLoader.resolveLayerPosition(resource.layers[0]!, resource)
    assert.deepEqual(position, { x: -43, y: -37 })
  }
})

for (const hide of ['raw_hide', 'dried_hide']) {
  test(`drying frame ${hide} and herbs share one shadow and render herbs above a late-loading hide`, async t => {
    const resourcePath = `dframe/${hide}_herbs`
    const resource = ResourceLoader.getResourceDef(resourcePath)!
    assert.ok(resource)
    assert.deepEqual(resource.offset, [29, 60])
    assert.equal(resource.layers.length, 3)
    assert.equal(resource.layers.filter(layer => layer.shadow).length, 1)
    const [base, herbs, shadow] = resource.layers
    assert.equal(base!.img, `obj/dframe/dframe_${hide}.png`)
    assert.equal(herbs!.img, 'obj/dframe/dframe_herbs.png')
    assert.equal(shadow!.img, 'obj/dframe/dframe_.png')
    assert.equal(shadow!.shadow, true)
    assert.equal(base!.interactive, true)
    assert.equal(herbs!.interactive, true)
    assert.equal(shadow!.interactive, undefined)
    const pending = new Map<string, (texture: Texture) => void>()
    const textures = new Map<string, Texture>()
    t.mock.method(ResourceLoader, 'loadTexture', (path: string) => new Promise<Texture>(resolve => pending.set(path, resolve)))
    for (const layer of resource.layers) {
      assert.deepEqual(ResourceLoader.resolveLayerPosition(layer, resource), { x: -29, y: -60 })
      const png = await readFile(resolve('public/assets/game', layer.img!))
      assert.equal(png.subarray(0, 8).toString('hex'), '89504e470d0a1a0a')
      if (!layer.shadow) assert.deepEqual([png.readUInt32BE(16), png.readUInt32BE(20)], [50, 73])
      textures.set(layer.img!, new Texture({ source: Texture.EMPTY.source }))
    }
    const view = new ObjectView({ entityId: 19, typeId: 19, resourcePath, position: { x: 0, y: 0 }, size: { x: 24, y: 8 } })
    t.after(() => { view.destroy(); for (const texture of textures.values()) texture.destroy() })
    for (const layer of [herbs!, shadow!, base!]) {
      pending.get(layer.img!)!(textures.get(layer.img!)!)
      await new Promise<void>(resolve => setImmediate(resolve))
    }
    const container = view.getContainer()
    container.sortChildren()
    assert.deepEqual(container.children.map(child => (child as Sprite).texture), [shadow!, base!, herbs!].map(layer => textures.get(layer.img!)))
    assert.deepEqual(container.children.map(child => [child.x, child.y]), [[-29, -60], [-29, -60], [-29, -60]])
    assert.equal(view.hasAnimatedFrames(), false)
  })
}

test('Hearth Fire resolves reviewed 70-percent flame assets with their shared anchor and timing', async () => {
  const resource = ResourceLoader.getResourceDef('hearth_fire')!
  const campfire = ResourceLoader.getResourceDef('campfire/burning')!
  assert.ok(resource, 'server resource hearth_fire must resolve without a preview override')
  assert.equal(resource.fx, undefined)
  assert.equal(resource.light?.tint, 0x2b8a1e, 'green illumination is independent of owner activity')
  assert.equal(resource.light?.radius, 80)
  assert.equal(campfire.fx?.preset, 'smoke', 'only a burning campfire uses continuous smoke')
  assert.equal(ResourceLoader.getResourceDef('campfire/unlit')?.fx, undefined)
  assert.notEqual(resource.light?.tint, campfire.light?.tint)
  assert.equal(resource.actor3d, undefined)
  assert.deepEqual(resource.layers[0], campfire.layers[0], 'wood base remains shared with the campfire')
  assert.deepEqual(resource.layers[2], campfire.layers[2], 'ground shadow remains shared with the campfire')
  const flame = resource.layers[1]!
  assert.equal(flame.fps, 4)
  assert.equal(flame.loop, true)
  assert.equal(flame.z, 1)
  assert.deepEqual(flame.frames!.map((frame) => frame.img), [1, 3, 2, 5, 4, 6, 7].map((frame) => `obj/hearth_fire/flame/frame_${frame}.png`))
  const { actions } = JSON.parse(await readFile(resolve('../data/actions/hearth_return.json'), 'utf8'))
  assert.equal(actions[0].id, 'travel_to_hearth_fire')
  assert.equal(actions[0].presentation.label, 'Travel to Hearth Fire')
  assert.equal(actions[0].presentation.menuIcon, `/assets/game/${flame.frames![0]!.img}`)
  const expectedHashes = [
	'f5e458d2f4471a9577c813f99c466ecb26d8b6d071cca5e6d4bed937c3847ecb',
	'616b86527ff27283136ea04872095a8ac9e89442759163f66c45e7bfec7c23ec',
	'bdb110458b0a974d7041658e6b6f6912558ff8b2b36baa6c0298f6b863d310a7',
	'e14bd902b97b24b4bd188c21e0134192bed01bd39c61ae69c464782914f22147',
	'8cb6abdf746e991ca84ec64b01c7b55c89793feff48a86f931efcd1f620fd590',
	'59174b0d2efbdcb94d8cbee05e2aa09274860faedd5efedaa25a7378fa6ce2e1',
	'1d992e3f796630d8f345410068a229c7f470c7b8db360ba60823afac018720a5',
  ]
  for (const [index, frame] of flame.frames!.entries()) {
	assert.deepEqual(ResourceLoader.resolveLayerPosition(flame, resource, frame.offset), { x: -48, y: -74 })
	const png = await readFile(resolve('public/assets/game', frame.img))
	assert.equal(png.subarray(0, 8).toString('hex'), '89504e470d0a1a0a')
	assert.equal(png.readUInt32BE(16), 96)
	assert.equal(png.readUInt32BE(20), 96)
	assert.equal(png[25], 6, 'flame frame must retain RGBA transparency')
	assert.equal(createHash('sha256').update(png).digest('hex'), expectedHashes[index], 'published frame must match the prepared 70-percent asset')
  }
})

test('replacing a corpse with a skeleton releases its actor and covers the sprite below its abdomen', async t => {
  const adapter = DOMAdapter.get()
  DOMAdapter.set({ ...adapter, createCanvas: () => ({ getContext: () => null }) as unknown as HTMLCanvasElement })
  t.after(() => DOMAdapter.set(adapter))
  t.mock.method(ResourceLoader, 'createSprite', async (layer: LayerDef, resource: ResourceDef) => {
    const sprite = new Sprite(Texture.EMPTY)
    const position = ResourceLoader.resolveLayerPosition(layer, resource)
    sprite.position.set(position.x, position.y)
    sprite.zIndex = ResourceLoader.resolveLayerZ(layer)
    return sprite
  })
  const { actor } = await fixtureActor()
  const releases = t.mock.fn(() => actor.destroy())
  const renderer = { create: () => ({ actor, sprite: new Sprite(Texture.EMPTY), immersionPx: 0 }), release: releases }
  const manager = new ObjectManager()
  manager.setParentContainer(new Container())
  manager.setActorRenderer(renderer as unknown as ActorRenderer)
  const common = { entityId: 17, position: { x: 50, y: 50 }, size: { x: 9, y: 9 } }
  manager.spawnObject({ ...common, typeId: 15, resourcePath: 'player' })
  const corpseContainer = manager.getObject(17)!.getContainer()
  manager.setKnockedOutPose(17, true)
  manager.spawnObject({ ...common, typeId: 17, resourcePath: 'player_skeleton' })
  assert.equal(releases.mock.callCount(), 1)
  assert.equal(corpseContainer.destroyed, true)
  assert.equal(manager.getObjectCount(), 1)
  const skeleton = manager.getObject(17)!
  assert.equal(skeleton.hasAnimatedFrames(), false)
  assert.equal(skeleton.getContainer().rotation, 0)
  const bounds = skeleton.computeScreenBounds()
  const container = skeleton.getContainer()
  assert.ok(bounds.minX <= container.x - 43)
  assert.ok(bounds.minY <= container.y - 37)
  assert.ok(bounds.maxX >= container.x + 42)
  assert.ok(bounds.maxY >= container.y + 48, 'canvas below the abdomen must remain visible at viewport edges')
  await Promise.resolve()
  const shadow = skeleton.getContainer().children.find(child => child.zIndex === -1)!
  assert.ok(shadow)
  assert.equal(shadow.visible, true)
  manager.setCarryVisualRelation(17, 99)
  assert.equal(shadow.visible, false, 'lifting must hide only the separate ground shadow')
  manager.clearCarryVisualRelation(17)
  assert.equal(shadow.visible, true)
  manager.clear()
})

// Synthetic test fixtures only: production meshes and animation files are not
// modified or generated by phase 1.
function fixtureRig() {
  const scene = new Group()
  const bones: Record<string, Bone> = {}
  function bone(name: string, parent: Group | Bone) {
    const joint = new Bone()
    joint.name = name
    bones[name] = joint
    parent.add(joint)
    return joint
  }
  const pelvis = bone('pelvis', scene)
  bone('leg', pelvis)
  for (const side of ['l', 'r']) {
    const clavicle = bone(`clavicle${side}`, pelvis)
    const forearm = bone(`forearm${side}`, clavicle)
    const hand = bone(`hand${side}`, forearm)
    const grip = new Group(); grip.name = `grip_${side}`; hand.add(grip)
    const socket = new Group(); socket.name = `forearm_${side}`; forearm.add(socket)
  }
  const clip = (name: string, factor: number) => new AnimationClip(name, 1, Object.keys(bones).map((name, index) =>
    new VectorKeyframeTrack(`${name}.position`, [0, 1], [factor * (index + 1), 0, 0, factor * (index + 2), 0, 0])))
  const animations = [clip('idle', 0), clip('walk', 1), clip('carry_idle', 2), clip('carry_walk', 3), clip('hold', 10),
    clip('crawl', 4), clip('run', 5), clip('fast_run', 6), clip('fall_down', 7)]
  // Keep existing track indices intact while giving the fall its anatomical anchor.
  const spine = new Bone(); spine.name = 'spine'; spine.position.set(.2, .4, .1); pelvis.add(spine)
  return { scene, animations, bones }
}

function gltf(scene: Group, animations: AnimationClip[] = []): ActorBundle {
  const manifest = {
    rigHash: 'fixture', sockets: { grip_l: 'grip_l', grip_r: 'grip_r', forearm_l: 'forearm_l', forearm_r: 'forearm_r' },
    clips: Object.fromEntries(animations.map(clip => [clip.name, { rigHash: 'fixture', duration: clip.duration, loop: clip.name !== 'fall_down',
      playback: ['walk', 'carry_walk', 'crawl', 'run', 'fast_run'].includes(clip.name) ? 'distance' : 'time',
      cycleDistanceTiles: clip.name === 'crawl' ? .8 : clip.name === 'run' ? 2.5 : clip.name === 'fast_run' ? 3 : 1.677975879375,
      channelMask: clip.tracks.map(track => track.name.split('.')[0]),
    }])),
  } as unknown as ActorManifest
  return { scene, animations, manifest }
}

function prop() {
  const scene = new Group()
  const mesh = new Mesh(new BoxGeometry(.1, .2, .1), new MeshStandardMaterial())
  mesh.name = 'test_prop'
  scene.add(mesh)
  return gltf(scene)
}

class FixtureCache {
  actionAnimations: Record<string, ActionAnimationDefinition> = {}
  get catalog() { return Promise.resolve({ manifests: {}, actionAnimations: this.actionAnimations, equipment: catalog }) }
  readonly assets = new Map<string, ActorBundle>()
  readonly pending = new Map<string, Promise<ActorBundle>>()
  readonly references = new Map<string, number>()
  readonly calls: string[] = []
  async acquire(url: string) {
    this.calls.push(url)
    const asset = await (this.pending.get(url) ?? Promise.resolve(this.assets.get(url)))
    if (!asset) throw new Error(`Fixture asset missing: ${url}`)
    this.references.set(url, (this.references.get(url) ?? 0) + 1)
    let released = false
    return { asset, release: () => {
      if (released) return
      released = true
      this.references.set(url, this.references.get(url)! - 1)
    } }
  }
  get liveReferences() { return [...this.references.values()].reduce((total, count) => total + count, 0) }
}

const axeURL = '/assets/game/equipment/test_axe.glb'
const shieldURL = '/assets/game/equipment/test_shield.glb'
const catalog: Record<string, EquipmentDefinition> = {
  stone_axe: { kind: 'rigid', assetId: axeURL, bindings: {
    right_hand: { socket: 'grip_r', armMotion: { kind: 'layered', idlePose: 'hold', walkPose: 'hold' }, transform: { position: [.1, 0, 0], scale: .5 } },
    left_hand: { socket: 'grip_l', armMotion: { kind: 'layered', idlePose: 'hold' } },
  } },
  shield: { kind: 'rigid', assetId: shieldURL, bindings: { left_hand: { socket: 'forearm_l', armMotion: { kind: 'layered', idlePose: 'hold' } } } },
  deferred: { kind: 'deferred' },
}

async function fixtureActor(actionAnimations: Record<string, ActionAnimationDefinition> = {}, initialFacing?: number) {
  const cache = new FixtureCache()
  cache.actionAnimations = actionAnimations
  const rig = fixtureRig()
  const bundle = gltf(rig.scene, rig.animations)
  cache.assets.set(COMMONER_ASSET_ID, { ...bundle, manifest: { ...bundle.manifest, id: COMMONER_ASSET_ID } })
  cache.assets.set(axeURL, prop())
  cache.assets.set(shieldURL, prop())
  const actor = new ActorInstance(cache)
  if (initialFacing !== undefined) actor.setFacingAngle(initialFacing)
  await actor.ready
  return { actor, cache }
}

function assertCenteredAbdomen(actor: ActorInstance, context: string) {
  const position = actor.root.getObjectByName('spine')!.matrixWorld.elements
  assert.ok(Math.abs(position[12]!) < 1e-6, `${context}: projected abdomen X`)
  const depth = position[14]! * Math.sin(ACTOR_RENDER.cameraElevation) - position[13]! * Math.cos(ACTOR_RENDER.cameraElevation)
  assert.ok(Math.abs(depth) < 1e-6, `${context}: projected abdomen Y`)
}

test('distance-driven walk samples the 3D clip continuously', async () => {
  const { actor } = await fixtureActor()
  actor.walking = true
  actor.distanceTiles = actor.cycleDistanceTiles * .10
  actor.updatePose(10)
  const first = actor.root.getObjectByName('pelvis')!.position.x
  actor.distanceTiles = actor.cycleDistanceTiles * .11
  actor.updatePose(20)
  const second = actor.root.getObjectByName('pelvis')!.position.x
  assert.notEqual(second, first, 'a sub-eighth stride movement must update the skeletal pose')
  actor.destroy()
})

test('confirmed modes select distinct distance-driven gaits, with carry and KO precedence', async () => {
  const { actor } = await fixtureActor()
  const baked = { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode: 'baked8' as const }
  try {
    actor.walking = true
    for (const [mode, clip, stride, factor] of [[0, 'crawl', .8, 4], [1, 'walk', 1.677975879375, 1], [2, 'run', 2.5, 5], [3, 'fast_run', 3, 6]] as const) {
      actor.movementMode = mode
      assert.equal(actor.locomotionClip, clip)
      assert.equal(actor.cycleDistanceTiles, stride)
      actor.distanceTiles = stride / 4
      actor.updatePose(1000, baked)
      assert.equal(actor.root.getObjectByName('pelvis')!.position.x, factor * 1.25)
      const revision = actor.revision
      actor.updatePose(2000, baked)
      assert.equal(actor.revision, revision, 'time alone cannot advance a gait')
    }
    actor.carrying = true
    actor.distanceTiles = actor.cycleDistanceTiles / 4
    actor.updatePose(3000, baked)
    assert.equal(actor.locomotionClip, 'carry_walk')
    assert.equal(actor.root.getObjectByName('pelvis')!.position.x, 3 * 1.25)
    actor.knockedOut = true
    actor.updatePose(4000, baked)
    assert.equal(actor.root.getObjectByName('pelvis')!.position.x, 14, 'KO uses the exact final authored pose and suppresses every gait and carry')
    actor.knockedOut = actor.carrying = actor.walking = false
    actor.updatePose(5000, baked)
    assert.equal(actor.root.getObjectByName('pelvis')!.position.x, 0, 'stopping restores idle')
    for (const mode of [4, 99]) {
      actor.movementMode = mode
      assert.equal(actor.locomotionClip, 'walk', 'swim and unknown modes retain the existing walk presentation')
    }
  } finally { actor.destroy() }
})

test('fall uses natural clip time at every frame rate, holds its exact endpoint and latches authoritative facing', async () => {
  for (const mode of ['hybrid3d', 'baked8'] as const) for (const fps of [30, 60, 144]) {
    const { actor } = await fixtureActor()
    try {
      const facing = -Math.PI / 4
      actor.walking = actor.carrying = true
      actor.setKnockedOutPose(true, 'transition', 1000, facing)
      const pelvis = actor.root.getObjectByName('pelvis')!
      const yaw = actorYawForScreenAngle(facing)
      for (let frame = 0; frame <= fps; frame++) {
        const now = 1000 + frame * 1000 / fps
        actor.updatePose(now, { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode })
        assert.ok(Math.abs(pelvis.position.x - 7 * (1 + frame / fps)) < 1e-6)
        assert.equal(actor.root.rotation.x, 0)
        assert.equal(actor.root.rotation.z, 0)
        assert.ok(Math.abs(actor.root.rotation.y - actorYawForScreenAngle(facing)) < 1e-6)
        assert.deepEqual(actor.root.scale.toArray(), [1, 1, 1])
        assert.equal(actor.root.position.y, 0, 'centering never changes the authored floor clearance')
        if (frame === 0) assert.equal(actor.root.position.lengthSq(), 0, 'fall starts at the standing feet anchor')
        if (frame === fps / 2) {
          assert.ok(Math.abs(actor.root.position.x - (-14.2 * Math.cos(yaw) - .1 * Math.sin(yaw)) / 2) < 1e-6)
          const screenCenterDepth = .4 / Math.tan(ACTOR_RENDER.cameraElevation)
          assert.ok(Math.abs(actor.root.position.z - (14.2 * Math.sin(yaw) - .1 * Math.cos(yaw) + screenCenterDepth) / 2) < 1e-6)
        }
        if (frame === fps) assertCenteredAbdomen(actor, `${mode}, ${fps} FPS`)
        assert.deepEqual(actor.outputFrame, ACTOR_RENDER.lyingFrame)
      }
      actor.setFacingAngle(Math.PI / 2)
      actor.setKnockedOutPose(true, 'transition', 2500, Math.PI / 2)
      actor.setKnockedOutPose(true, 'snapshot', 3000, 0)
      actor.updatePose(4000, { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode })
      assert.equal(pelvis.position.x, 14, 'repeat KO, death and snapshots retain the last frame')
      assert.ok(Math.abs(actor.root.rotation.y - actorYawForScreenAngle(facing)) < 1e-6)
      assert.equal(actor.updatePose(9000, { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode }), false, 'terminal pose stays cached')
      actor.walking = actor.carrying = false
      actor.setKnockedOutPose(false)
      actor.updatePose(9500)
      assert.equal(pelvis.position.x, 0, 'confirmed stand-up restores ordinary idle')
      assert.equal(actor.root.position.lengthSq(), 0, 'standing restores the feet anchor')
    } finally { actor.destroy() }
  }
})

test('visible terminal abdomen centers on the entity in every heading for live falls and late snapshots', async () => {
  for (const mode of ['hybrid3d', 'baked8'] as const) {
    const { actor } = await fixtureActor()
    try {
      const pelvis = actor.root.getObjectByName('pelvis')!, spine = actor.root.getObjectByName('spine')!
      for (let direction = 0; direction < 8; direction++) {
        const facing = screenFacingAngle(direction)
        actor.setKnockedOutPose(false)
        actor.setKnockedOutPose(true, 'transition', 1000, facing)
        actor.updatePose(2000, { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode })
        const liveEndpoint = actor.root.position.clone()
        assert.equal(pelvis.position.x, 14, 'centering leaves the exact local clip endpoint unchanged')
        assert.deepEqual(spine.position.toArray(), [.2, .4, .1])
        assertCenteredAbdomen(actor, `${mode}, heading ${direction}, live fall`)
        assert.equal(actor.root.position.y, 0)
        assert.deepEqual(actor.root.scale.toArray(), [1, 1, 1])
        actor.setKnockedOutPose(false)
        actor.updatePose(2500, { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode })
        assert.equal(actor.root.position.lengthSq(), 0)
        actor.setKnockedOutPose(true, 'snapshot', 3000, facing)
        actor.updatePose(3000, { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode })
        assert.ok(actor.root.position.distanceTo(liveEndpoint) < 1e-6, 'late snapshot uses the same centered endpoint')
        assertCenteredAbdomen(actor, `${mode}, heading ${direction}, snapshot`)
      }
    } finally { actor.destroy() }
  }
})

test('late snapshots settle immediately and a culled fall resumes at current time without replay', async () => {
  const { actor } = await fixtureActor()
  try {
    actor.setKnockedOutPose(true, 'snapshot', 1000, 0)
    actor.updatePose(1000)
    assert.equal(actor.root.getObjectByName('pelvis')!.position.x, 14)
    const snapshotCenter = actor.root.position.clone()
    const snapshotShadow = { ...actor.groundShadow }
    actor.setKnockedOutPose(false)
    actor.setKnockedOutPose(true, 'transition', 2000, 0)
    actor.updatePose(2250)
    assert.equal(actor.root.getObjectByName('pelvis')!.position.x, 8.75)
    actor.updatePose(9000)
    assert.equal(actor.root.getObjectByName('pelvis')!.position.x, 14)
    assert.ok(actor.root.position.distanceTo(snapshotCenter) < 1e-6, 'culling cannot change the final centered anchor')
    assert.deepEqual(actor.groundShadow, snapshotShadow, 'ground contact follows the same centered endpoint')
  } finally { actor.destroy() }
})

test('fall input survives model loading, but confirmed stand-up before readiness cancels it', async t => {
  let nowMs = 1000
  t.mock.method(performance, 'now', () => nowMs)
  for (const cancel of [false, true]) {
    const rig = fixtureRig(), cache = new FixtureCache()
    const bundle = gltf(rig.scene, rig.animations)
    let finish!: (asset: ActorBundle) => void
    cache.pending.set(COMMONER_ASSET_ID, new Promise(resolve => { finish = resolve }))
    const actor = new ActorInstance(cache)
    actor.setKnockedOutPose(true, 'transition', nowMs, -Math.PI / 2)
    if (cancel) actor.setKnockedOutPose(false)
    nowMs += 2000
    finish(bundle)
    await actor.ready
    try {
      assert.equal(actor.root.getObjectByName('pelvis')!.position.x, cancel ? 0 : 14)
      if (cancel) assert.equal(actor.root.position.lengthSq(), 0)
      else assertCenteredAbdomen(actor, 'deferred readiness')
      if (!cancel) assert.equal(actor.updatePose(nowMs + 1000), false, 'late readiness cannot replay the fall')
    } finally { actor.destroy() }
  }
})

test('gait switches and reversals blend from the displayed pose without changing distance', async () => {
  const { actor } = await fixtureActor()
  try {
    actor.walking = true
    actor.distanceTiles = actor.cycleDistanceTiles / 4
    actor.updatePose(1000)
    actor.updatePose(2000)
    const pelvis = actor.root.getObjectByName('pelvis')!
    const before = pelvis.position.x, distance = actor.distanceTiles
    actor.movementMode = 2
    actor.updatePose(2000)
    assert.equal(pelvis.position.x, before, 'switch begins at the outgoing gait')
    actor.updatePose(2000 + ACTOR_RENDER.locomotionBlendMs / 2)
    assert.ok(pelvis.position.x > before, 'the run contributes during the transition')
    const middle = pelvis.position.x
    actor.movementMode = 0
    actor.updatePose(2000 + ACTOR_RENDER.locomotionBlendMs / 2)
    assert.equal(pelvis.position.x, middle, 'reversal starts from the current mixture')
    actor.updatePose(3000)
    assert.equal(actor.distanceTiles, distance)
    assert.ok(Math.abs(pelvis.position.x - 4 * (1 + distance / .8)) < 1e-6)
  } finally { actor.destroy() }
})

test('skeletal weights start in 500ms, stop in 300ms and reverse continuously', async () => {
  const { actor } = await fixtureActor()
  try {
    const pelvis = actor.root.getObjectByName('pelvis')!
    const now = Math.ceil(performance.now())
    actor.distanceTiles = actor.cycleDistanceTiles * .5
    actor.walking = true
    actor.updatePose(now)
    assert.equal(pelvis.position.x, 0, 'start must retain idle at zero weight')
    actor.updatePose(now + 250)
    assert.equal(pelvis.position.x, .75)
    actor.updatePose(now + 500)
    assert.equal(pelvis.position.x, 1.5)
    actor.walking = false
    actor.updatePose(now + 600)
    assert.equal(pelvis.position.x, 1.5, 'stop must retain the outgoing walk phase')
    actor.updatePose(now + 750)
    assert.equal(pelvis.position.x, .75)
    actor.distanceTiles = 0 // ObjectView resets accumulated distance on stop.
    actor.walking = true
    actor.updatePose(now + 750)
    assert.equal(pelvis.position.x, .75, 'reversal must preserve the current weights')
    actor.updatePose(now + 1000)
    assert.equal(pelvis.position.x, 1.125)
    actor.updatePose(now + 1250)
    assert.equal(pelvis.position.x, 1.5)
    actor.walking = false
    actor.updatePose(now + 1400)
    actor.updatePose(now + 1700)
    assert.equal(pelvis.position.x, 0)
    assert.equal(actor.updatePose(now + 1701), false, 'settled idle must remain cacheable')
  } finally { actor.destroy() }
})

test('position stop progress drives skeletal weights without another idle tail', async () => {
  const { actor } = await fixtureActor()
  try {
    const now = Math.ceil(performance.now())
    const pelvis = actor.root.getObjectByName('pelvis')!
    actor.walking = true
    actor.updatePose(now)
    actor.updatePose(now + 500)
    actor.stopProgress = 0
    actor.updatePose(now + 600)
    assert.equal(pelvis.position.x, 1)
    actor.stopProgress = .5
    actor.updatePose(now + 750)
    assert.equal(pelvis.position.x, .5)
    actor.stopProgress = 1
    actor.walking = false
    actor.updatePose(now + 900)
    assert.equal(pelvis.position.x, 0)
    assert.equal(actor.updatePose(now + 901), false)
  } finally { actor.destroy() }
})

test('baked8 starts immediately and holds its walk frame while position is still settling', async () => {
  const { actor } = await fixtureActor()
  try {
    const now = Math.ceil(performance.now())
    const settings = { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode: 'baked8' as const }
    const pelvis = actor.root.getObjectByName('pelvis')!
    actor.walking = true
    actor.distanceTiles = actor.cycleDistanceTiles * .25
    actor.updatePose(now, settings)
    assert.notEqual(pelvis.position.x, 0, 'baked8 must not blend the start of the walk pose')

    actor.stopProgress = 0
    assert.equal(actor.updatePose(now + 100, settings), false, 'the initial stop must keep the existing baked frame')
    const heldPose = pelvis.position.x
    const heldRevision = actor.revision

    actor.stopProgress = .5
    assert.equal(actor.updatePose(now + 250, settings), false, 'intermediate stop progress must not blend a new pose')
    assert.equal(actor.revision, heldRevision)
    assert.equal(pelvis.position.x, heldPose)

    actor.walking = false
    actor.stopProgress = 1
    assert.equal(actor.updatePose(now + 400, settings), true, 'completed stop must produce the idle pose')
    assert.equal(pelvis.position.x, 0)
  } finally { actor.destroy() }
})

test('the first loaded actor pose uses supplied facing without turning from the default', async () => {
  const screenAngle = screenFacingAngleFromDisplacement(0, -1)!
  const { actor } = await fixtureActor({}, screenAngle)
  try {
    const expected = actorYawForScreenAngle(screenAngle)
    const difference = Math.atan2(Math.sin(actor.root.rotation.y - expected), Math.cos(actor.root.rotation.y - expected))
    assert.ok(Math.abs(difference) < 1e-6, 'the first pose must already match spawn heading')
  } finally { actor.destroy() }
})

test('hybrid mode turns continuously while baked8 rounds Three.js output to eight angles', async () => {
  const { actor } = await fixtureActor()
  const angularDistance = (first: number, second: number) => Math.abs(Math.atan2(Math.sin(first - second), Math.cos(first - second)))
  actor.setFacingAngle(-Math.PI / 2)
  actor.updatePose(0, DEFAULT_ACTOR_RENDER_SETTINGS)
  actor.updatePose(250, DEFAULT_ACTOR_RENDER_SETTINGS)
  assert.ok(angularDistance(actor.root.rotation.y, actorYawForScreenAngle(0)) < 1e-6,
    'a 180-degree target must be halfway through its turn after 250ms')
  actor.setFacingAngle(Math.PI / 10)
  actor.updatePose(300, { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode: 'baked8' })
  assert.ok(angularDistance(actor.root.rotation.y, actorYawForScreenAngle(0)) < 1e-6,
    'baked8 must round the current Three.js bake to the nearest eight-direction angle')
  actor.destroy()
})

test('an action-facing actor returns to the latest server heading after its transient override ends', async t => {
  const adapter = DOMAdapter.get()
  DOMAdapter.set({ ...adapter, createCanvas: () => ({ getContext: () => null }) as unknown as HTMLCanvasElement })
  t.after(() => DOMAdapter.set(adapter))
  t.mock.method(ResourceLoader, 'getResourceDef', () => ({ actor3d: true, layers: [] }))
  const definition: ActionAnimationDefinition = {
    key: 'test_heading_override', actor: COMMONER_ASSET_ID,
    variants: [{ clip: 'hold', equipment: [] }], eligibility: ['stationary', 'not_carrying'],
    facing: 'target', blend_ms: 120,
    frame: { width: 128, height: 128, origin_x: 64, origin_y: 116 },
  }
  for (const mode of ['hybrid3d', 'baked8'] as const) {
    const { actor } = await fixtureActor({ [definition.key]: definition })
    const renderer = { create: () => ({ actor, sprite: new Sprite(Texture.EMPTY), immersionPx: 0 }), release: () => actor.destroy() }
    const view = new ObjectView({ entityId: 17, typeId: 1, resourcePath: 'player', position: { x: 50, y: 50, heading: Math.PI / 2 }, size: { x: 4, y: 4 } }, renderer as unknown as ActorRenderer)
    const settings = { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode }
    const assertHeading = (heading: number, message: string) => {
      const screen = screenFacingAngleFromDisplacement(Math.cos(heading), Math.sin(heading))!
      const presentationAngle = mode === 'baked8' ? Math.round(screen / (Math.PI / 4)) * Math.PI / 4 : screen
      const expected = actorYawForScreenAngle(presentationAngle)
      const difference = Math.atan2(Math.sin(actor.root.rotation.y - expected), Math.cos(actor.root.rotation.y - expected))
      assert.ok(Math.abs(difference) < 1e-6, `${mode}: ${message}`)
    }
    try {
      await actor.ready
      const now = performance.now() + 1000
      actor.updatePose(now, settings)
      actor.updatePose(now + 500, settings)
      assertHeading(Math.PI / 2, 'spawn must rotate the actual actor to its server heading')
      view.setActionAnimation({ generation: '0:4294967297', revision: '1', animationKey: definition.key,
        elapsedTicks: 0, totalTicks: 20, tickDurationMs: 100, serverTimeMs: 10000, facingAngle: 0 })
      view.updateActionAnimation(now + 600, 10000)
      actor.updatePose(now + 600, settings)
      actor.updatePose(now + 1100, settings)
      assertHeading(0, 'the active action must own the actual actor facing')
      view.setHeading(Math.PI)
      view.updateActionAnimation(now + 1200, 10500)
      actor.updatePose(now + 1200, settings)
      actor.updatePose(now + 1700, settings)
      assertHeading(0, 'a new base heading must not alter the action-facing pose')
      view.setActionAnimation(null)
      view.updateActionAnimation(now + 1800, 11000)
      actor.updatePose(now + 1800, settings)
      actor.updatePose(now + 2300, settings)
      assertHeading(Math.PI, 'ending the action must rotate back to the latest server heading')
    } finally { view.destroy() }
  }
})

test('sockets retain authored transforms and follow their hand or forearm bone', () => {
  const rig = fixtureRig()
  const authored = rig.scene.getObjectByName('grip_l')!
  authored.position.set(1, 2, 3)
  rig.bones.handl!.add(authored)
  const sockets = new ActorSockets(rig.scene)
  assert.equal(sockets.get('grip_l'), authored)
  assert.equal(sockets.get('grip_r').parent, rig.bones.handr)
  assert.equal(sockets.get('forearm_l').parent, rig.bones.forearml)
  rig.bones.handl!.position.set(4, 5, 6)
  rig.scene.updateMatrixWorld(true)
  assert.deepEqual(authored.getWorldPosition(new Vector3()).toArray(), [5, 7, 9])
})

test('independent masks survive repeated locomotion writes, exclude torso/legs and fade out', () => {
  const rig = fixtureRig()
  const layers = new ActorArmLayers(rig.scene, rig.animations, 100)
  layers.setPose('right', 'hold', 0, 0)
  layers.apply(100)
  const right = rig.bones.handr!.position.x
  assert.ok(right > 0)
  for (let frame = 0; frame < 5; frame++) {
    for (const bone of Object.values(rig.bones)) bone.position.x = frame + 1
    layers.apply(200 + frame)
    assert.equal(rig.bones.handr!.position.x, right, 'constant held pose must be applied every frame')
    assert.equal(rig.bones.handl!.position.x, frame + 1)
    assert.equal(rig.bones.pelvis!.position.x, frame + 1)
    assert.equal(rig.bones.leg!.position.x, frame + 1)
  }
  layers.setPose('left', 'hold', .5, 300)
  layers.apply(400)
  assert.ok(rig.bones.handl!.position.x > 5)
  assert.equal(rig.bones.handr!.position.x, right)
  layers.setPose('right', null, 0, 400)
  rig.bones.handr!.position.x = 2
  layers.apply(450)
  assert.equal(rig.bones.handr!.position.x, (right + 2) / 2)
  rig.bones.handr!.position.x = 3
  layers.apply(500)
  assert.equal(rig.bones.handr!.position.x, 3)
  assert.equal(layers.transitioning, false)
  assert.throws(() => layers.setPose('left', 'missing'))
  assert.throws(() => layers.setPose('left', 'hold', -1))
  layers.destroy()
})

test('rigid equipment supports duplicate assets in separate slots, shield socket, carry priority and cleanup', async () => {
  const { actor, cache } = await fixtureActor()
  let sourceMaterialDisposals = 0
  const sourceMesh = cache.assets.get(axeURL)!.scene.getObjectByName('test_prop') as Mesh
  ;(sourceMesh.material as MeshStandardMaterial).addEventListener('dispose', () => sourceMaterialDisposals++)
  try {
    await actor.setEquipment([{ slot: 'left_hand', visualKey: 'stone_axe' }, { slot: 'right_hand', visualKey: 'stone_axe' }])
    const left = actor.root.getObjectByName('grip_l')!
    const right = actor.root.getObjectByName('grip_r')!
    assert.equal(left.children.length, 1)
    assert.equal(right.children.length, 1)
    assert.notEqual(left.children[0], right.children[0])
    assert.equal(cache.references.get(axeURL), 2)
    const mesh = right.getObjectByName('test_prop') as Mesh
    assert.equal(mesh.geometry, sourceMesh.geometry, 'immutable geometry is shared')
    assert.notEqual(mesh.material, sourceMesh.material, 'actor owns only its pixel material')
    assert.equal((mesh.material as ShaderMaterial).defines.ACTOR_RIGID, 1)
    assert.equal(right.children[0]!.scale.x, .5)
    let disposed = 0
    ;(mesh.material as ShaderMaterial).addEventListener('dispose', () => disposed++)
    actor.carrying = true
    actor.updatePose(performance.now() + 500)
    assert.equal(left.children[0]!.visible, false)
    assert.equal(right.children[0]!.visible, false)
    actor.carrying = false
    actor.updatePose(performance.now() + 600)
    assert.equal(right.children[0]!.visible, true)
    await actor.setEquipment([{ slot: 'left_hand', visualKey: 'shield' }, { slot: 'right_hand', visualKey: 'stone_axe' }])
    assert.equal(left.children.length, 0)
    assert.equal(actor.root.getObjectByName('forearm_l')!.children.length, 1)
    assert.equal(disposed, 1)
    assert.equal(cache.references.get(axeURL), 1)
    await actor.setEquipment([{ slot: 'right_hand', visualKey: 'future_sword' }])
    assert.equal(right.children.length, 0)
    assert.equal(cache.liveReferences, 1)
    assert.deepEqual(actor.equippedVisuals, [{ slot: 'right_hand', visualKey: 'future_sword' }])
    const calls = cache.calls.length
    await actor.setEquipment([{ slot: 'left_hand', visualKey: 'deferred' }])
    assert.equal(cache.calls.length, calls, 'no nonexistent phase-2 asset request')
  } finally { actor.destroy() }
  assert.equal(cache.liveReferences, 0)
  assert.equal(sourceMaterialDisposals, 0, 'shared cache resources must not be disposed by actors')
})

test('failed or superseded loads are atomic and do not leak or revive old equipment', async () => {
  const { actor, cache } = await fixtureActor()
  try {
    await actor.setEquipment([{ slot: 'right_hand', visualKey: 'stone_axe' }])
    const right = actor.root.getObjectByName('grip_r')!
    const original = right.children[0]
    await assert.rejects(actor.setEquipment([{ slot: 'right_hand', visualKey: 'shield' }]))
    assert.equal(right.children[0], original)
    cache.assets.delete(shieldURL)
    await assert.rejects(actor.setEquipment([{ slot: 'left_hand', visualKey: 'shield' }, { slot: 'right_hand', visualKey: 'stone_axe' }]))
    assert.equal(right.children[0], original)
    assert.equal(cache.liveReferences, 2)
    let finish!: (asset: ActorBundle) => void
    cache.pending.set(shieldURL, new Promise((resolve) => { finish = resolve }))
    const older = actor.setEquipment([{ slot: 'left_hand', visualKey: 'shield' }])
    await actor.setEquipment([])
    finish(prop())
    await older
    assert.deepEqual(actor.equippedVisuals, [])
    assert.equal(cache.liveReferences, 1)
    let finishDestroyed!: (asset: ActorBundle) => void
    cache.pending.set(shieldURL, new Promise((resolve) => { finishDestroyed = resolve }))
    const loading = actor.setEquipment([{ slot: 'left_hand', visualKey: 'shield' }])
    actor.destroy()
    finishDestroyed(prop())
    await loading
    assert.equal(cache.liveReferences, 0)
  } finally { actor.destroy() }
})

test('arm transitions advance while idle; carry keeps base pose and locomotion phase unchanged', async () => {
  const { actor } = await fixtureActor()
  try {
    const hand = actor.root.getObjectByName('handr')!
    actor.setArmPose('right', 'hold')
    const now = performance.now()
    assert.equal(actor.updatePose(now), true)
    const start = hand.position.x
    assert.equal(actor.updatePose(now + 200), true)
    assert.ok(hand.position.x > start)
    assert.equal(actor.updatePose(now + 201), false)
    const held = hand.position.x
    actor.walking = true
    actor.updatePose(now + 250)
    for (const distance of [.15, .4, .9]) {
      actor.distanceTiles = distance
      actor.updatePose(now + 300)
      assert.equal(hand.position.x, held)
      assert.notEqual(actor.root.getObjectByName('leg')!.position.x, 0)
    }
    const distance = actor.distanceTiles
    actor.carrying = true
    actor.updatePose(now + 400)
    assert.notEqual(hand.position.x, held)
    assert.equal(actor.distanceTiles, distance)
    actor.carrying = false
    actor.updatePose(now + 500)
    assert.equal(hand.position.x, held)
    actor.setArmPose('right', null)
    actor.walking = false
    actor.updatePose(now + 600)
    actor.updatePose(now + 1100)
    assert.equal(hand.position.x, 0)
  } finally { actor.destroy() }
})

test('equipment arm sampling follows distance without restarting the transition or touching the free arm', async () => {
  const { actor } = await fixtureActor()
  try {
    await actor.setEquipment([{ slot: 'right_hand', visualKey: 'stone_axe' }])
    const now = performance.now() + 200
    actor.updatePose(now)
    const right = actor.root.getObjectByName('handr')!
    const left = actor.root.getObjectByName('handl')!
    const heldIdle = right.position.x
    actor.walking = true
    const samples: number[] = []
    for (let phase = 0; phase < 8; phase++) {
      actor.distanceTiles = phase / 8 * actor.cycleDistanceTiles
      actor.updatePose(now + phase * 30)
      samples.push(right.position.x)
      assert.equal(right.position.x, heldIdle + phase / 8 * 10)
      assert.ok(left.position.x < heldIdle, 'free hand must use base locomotion')
    }
    assert.equal(new Set(samples).size, 8)
    actor.updatePose(now + 1000)
    assert.equal(actor.updatePose(now + 1001), false, 'after blending, wall clock alone must not advance a distance-driven arm')
    actor.walking = false
    actor.updatePose(now + 1100)
    assert.equal(right.position.x, heldIdle)
    await actor.setEquipment([])
    actor.updatePose(now + 1800)
    assert.equal(right.position.x, 0)
  } finally { actor.destroy() }
})

test('ordinary axe carrying preserves the normal arm animation and uses loaded stride metadata', async () => {
  const cache = new FixtureCache()
  const rig = fixtureRig()
  const asset = gltf(rig.scene, rig.animations)
  asset.manifest.clips.walk!.cycleDistanceTiles = 2
  asset.manifest.clips.carry_walk!.cycleDistanceTiles = 2
  cache.assets.set(COMMONER_ASSET_ID, asset)
  cache.assets.set(axeURL, prop())
  const actor = new ActorInstance({ acquire: cache.acquire.bind(cache), catalog: Promise.resolve({ manifests: {}, actionAnimations: {}, equipment: {
    stone_axe: { kind: 'rigid', assetId: axeURL, bindings: { right_hand: { socket: 'grip_r', armMotion: { kind: 'ordinary' } } } },
  } }) })
  await actor.ready
  try {
    actor.walking = true
    actor.distanceTiles = 1
    actor.updatePose(0, { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode: 'baked8' })
    const bare = actor.root.getObjectByName('handr')!.position.clone()
    await actor.setEquipment([{ slot: 'right_hand', visualKey: 'stone_axe' }])
    actor.updatePose(1000, { ...DEFAULT_ACTOR_RENDER_SETTINGS, mode: 'baked8' })
    assert.deepEqual(actor.root.getObjectByName('handr')!.position.toArray(), bare.toArray())
    assert.equal(actor.cycleDistanceTiles, 2)
  } finally { actor.destroy() }
  assert.equal(cache.liveReferences, 0)
})

test('actor readiness failure releases its acquired model lease', async () => {
  const cache = new FixtureCache(); const rig = fixtureRig()
  rig.scene.getObjectByName('grip_l')!.removeFromParent()
  cache.assets.set(COMMONER_ASSET_ID, gltf(rig.scene, rig.animations))
  const actor = new ActorInstance(cache)
  await assert.rejects(actor.ready, /socket/)
  assert.equal(actor.isReady, false)
  assert.equal(cache.liveReferences, 0)
  actor.destroy()
})


const visualUnbind: ActionAnimationDefinition = {
  key: 'test_visual_unbind', actor: COMMONER_ASSET_ID,
  variants: [{ clip: 'hold', equipment: [{ slot: 'right_hand', visual_key: 'stone_axe' }] }],
  eligibility: ['stationary', 'not_carrying'], facing: 'preserve', blend_ms: 120,
  frame: { width: 128, height: 128, origin_x: 64, origin_y: 116 },
  unbind_equipment_slots: ['right_hand'],
}

test('visual unbind retains the same equipment object, transform, selection and lease until rebind', async () => {
  const { actor, cache } = await fixtureActor({ [visualUnbind.key]: visualUnbind })
  try {
    const equipped = [{ slot: 'right_hand' as const, visualKey: 'stone_axe' }, { slot: 'left_hand' as const, visualKey: 'shield' }]
    await actor.setEquipment(equipped)
    const right = actor.root.getObjectByName('grip_r')!, left = actor.root.getObjectByName('forearm_l')!
    const piece = right.children[0]!, other = left.children[0]!
    const transform = piece.matrix.toArray(), calls = cache.calls.length, references = cache.liveReferences
    const now = performance.now() + 1000
    actor.updatePose(now); actor.acknowledgeRender()
    actor.setActionAnimation({ key: visualUnbind.key, phase: .5 })
    assert.equal(actor.updatePose(now), true, 'entry with identical base frame must invalidate the render')
    assert.equal(actor.needsImmediateRender, true)
    assert.equal(piece.parent, null)
    assert.equal(other.parent, left)
    assert.deepEqual(actor.equippedVisuals, equipped, 'selection still sees authoritative equipment')
    actor.updatePose(now + 120)
    actor.setActionAnimation({ key: visualUnbind.key, phase: 1 })
    actor.updatePose(now + 10000)
    assert.equal(piece.parent, null)
    actor.setActionAnimation({ key: visualUnbind.key, phase: 0 })
    actor.updatePose(now + 10001)
    assert.equal(piece.parent, null)
    actor.setActionAnimation(null)
    actor.updatePose(now + 10100)
    assert.equal(piece.parent, null)
    actor.updatePose(now + 10220)
    assert.equal(right.children[0], piece)
    assert.deepEqual(piece.matrix.toArray(), transform)
    assert.equal(cache.calls.length, calls, 'rebind must not acquire the asset again')
    assert.equal(cache.liveReferences, references)
  } finally { actor.destroy() }
  assert.equal(cache.liveReferences, 0)
})

test('late equipment, swaps and cancellation use the current unbind state without reviving replaced objects', async () => {
  const definition = { ...visualUnbind, variants: [{ clip: 'hold', equipment: [] }], blend_ms: 0,
    unbind_equipment_slots: ['left_hand' as const, 'right_hand' as const] }
  const { actor, cache } = await fixtureActor({ [definition.key]: definition })
  try {
    await actor.setEquipment([{ slot: 'right_hand', visualKey: 'stone_axe' }])
    const right = actor.root.getObjectByName('grip_r')!, left = actor.root.getObjectByName('forearm_l')!
    const old = right.children[0]!
    actor.setActionAnimation({ key: definition.key, phase: .4 })
    actor.updatePose()
    let finish!: (asset: ActorBundle) => void
    cache.pending.set(shieldURL, new Promise(resolve => { finish = resolve }))
    const loading = actor.setEquipment([{ slot: 'left_hand', visualKey: 'shield' }])
    actor.updatePose()
    assert.equal(old.parent, null)
    finish(prop()); await loading
    assert.equal(left.children.length, 0, 'late new equipment must remain detached')
    assert.equal(cache.references.get(axeURL), 0, 'replaced detached equipment is released')
    assert.equal(cache.references.get(shieldURL), 1)
    actor.setActionAnimation(null); actor.updatePose()
    assert.equal(left.children.length, 1)
    assert.equal(right.children.length, 0)
    assert.equal(old.parent, null)
    const current = left.children[0]!
    actor.setActionAnimation({ key: definition.key, phase: .7 }); actor.updatePose()
    assert.equal(current.parent, null)
    cache.pending.set(shieldURL, new Promise(resolve => { finish = resolve }))
    const afterCancel = actor.setEquipment([{ slot: 'left_hand', visualKey: 'shield' }])
    actor.setActionAnimation(null); actor.updatePose()
    finish(prop()); await afterCancel
    assert.equal(left.children.length, 1, 'canceled unbind must not affect a later load')
    assert.notEqual(left.children[0], current)
    assert.equal(current.parent, null)
  } finally { actor.destroy() }
  assert.equal(cache.liveReferences, 0)
})

test('equipment without a low-detail model stays visible through zoom changes and loads while zoomed out', async () => {
  const { actor, cache } = await fixtureActor()
  try {
    for (const assetId of [axeURL, shieldURL]) cache.assets.get(assetId)!.scene.getObjectByName('test_prop')!.userData.lod = 0
    await actor.setEquipment([{ slot: 'right_hand', visualKey: 'stone_axe' }])
    const right = actor.root.getObjectByName('grip_r')!
    const mesh = right.getObjectByName('test_prop')!
    for (const lowDetail of [true, false, true]) {
      actor.acknowledgeRender()
      actor.setLowDetail(lowDetail)
      assert.equal(mesh.visible, true, 'zoom must not hide equipment without a replacement LOD')
      assert.equal(actor.needsImmediateRender, true)
    }
    await actor.setEquipment([{ slot: 'left_hand', visualKey: 'shield' }])
    assert.equal(right.children.length, 0)
    const shield = actor.root.getObjectByName('forearm_l')!.getObjectByName('test_prop')!
    assert.equal(shield.visible, true, 'equipment loaded while zoomed out must be visible immediately')
    actor.setLowDetail(false)
    assert.equal(shield.visible, true)
  } finally { actor.destroy() }
  assert.equal(cache.liveReferences, 0)
})

test('equipment selects its own low-detail model while other equipped items retain their only model', async () => {
  const { actor, cache } = await fixtureActor()
  try {
    const axe = cache.assets.get(axeURL)!.scene
    const high = axe.getObjectByName('test_prop')!
    high.userData.lod = 0
    const low = high.clone()
    low.name = 'test_prop_low'
    low.userData.lod = 1
    axe.add(low)
    cache.assets.get(shieldURL)!.scene.getObjectByName('test_prop')!.userData.lod = 0
    actor.setLowDetail(true)
    await actor.setEquipment([{ slot: 'right_hand', visualKey: 'stone_axe' }, { slot: 'left_hand', visualKey: 'shield' }])
    const right = actor.root.getObjectByName('grip_r')!
    const shield = actor.root.getObjectByName('forearm_l')!.getObjectByName('test_prop')!
    for (const lowDetail of [true, false, true]) {
      actor.setLowDetail(lowDetail)
      assert.equal(right.getObjectByName('test_prop')!.visible, !lowDetail)
      assert.equal(right.getObjectByName('test_prop_low')!.visible, lowDetail)
      assert.equal(shield.visible, true, 'another item having a low-detail model must not hide the shield')
    }
  } finally { actor.destroy() }
  assert.equal(cache.liveReferences, 0)
})

test('detached equipment retains its only LOD and honors carry, knockout and destruction during a pending replacement', async () => {
  const definition = { ...visualUnbind, variants: [{ clip: 'hold', equipment: [] }], blend_ms: 0 }
  const { actor, cache } = await fixtureActor({ [definition.key]: definition })
  const sourceMesh = cache.assets.get(axeURL)!.scene.getObjectByName('test_prop')!
  sourceMesh.userData.lod = 0
  await actor.setEquipment([{ slot: 'right_hand', visualKey: 'stone_axe' }])
  const right = actor.root.getObjectByName('grip_r')!, piece = right.children[0]!
  actor.setActionAnimation({ key: definition.key, phase: .5 }); actor.updatePose()
  actor.setLowDetail(true)
  assert.equal(piece.getObjectByName('test_prop')!.visible, true)
  actor.setLowDetail(false)
  assert.equal(piece.getObjectByName('test_prop')!.visible, true)
  actor.carrying = true; actor.updatePose()
  assert.equal(piece.parent, right)
  assert.equal(piece.visible, false, 'carry visibility still wins after rebind')
  actor.carrying = false; actor.updatePose()
  assert.equal(piece.parent, null)
  actor.knockedOut = true; actor.updatePose()
  assert.equal(piece.parent, right)
  actor.knockedOut = false; actor.updatePose()
  assert.equal(piece.parent, null)
  let finish!: (asset: ActorBundle) => void
  cache.pending.set(shieldURL, new Promise(resolve => { finish = resolve }))
  const loading = actor.setEquipment([{ slot: 'left_hand', visualKey: 'shield' }])
  actor.destroy()
  finish(prop()); await loading
  assert.equal(cache.liveReferences, 0)
  assert.equal(piece.parent, null)
  assert.equal(actor.root.children.length, 0)
})
