import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createPinia, setActivePinia } from 'pinia'
import { gameFacade } from '../src/game/GameFacade'
import { soundManager } from '../src/game/SoundManager'
import { registerMessageHandlers } from '../src/network/handlers'
import { messageDispatcher } from '../src/network/MessageDispatcher'
import { proto } from '../src/network/proto/packets.js'
import { useGameStore } from '../src/stores/gameStore'
import { setWorldParams } from './serverConstantsFixture'

test('return to the surface drops old combat telegraphs even when the entity ID is reused', t => {
  setActivePinia(createPinia())
  const game = useGameStore()
  game.setConnectionState('connected')
  t.mock.method(gameFacade, 'resetWorld', () => {})
  t.mock.method(gameFacade, 'spawnObject', () => {})
  t.mock.method(soundManager, 'initialize', async () => ({ manifests: {}, equipment: {}, actionAnimations: {} }))
  const rendered = t.mock.method(gameFacade, 'setCombatTelegraph', () => {})
  setWorldParams(12, 4)
  registerMessageHandlers()
  const dispatch = (packet: proto.IServerMessage) =>
    messageDispatcher.dispatch(proto.ServerMessage.decode(proto.ServerMessage.encode(packet).finish()))
  const enter = (streamEpoch: number, generation: string) => {
    dispatch({ playerEnterWorld: { entityId: 17, streamEpoch } })
    dispatch({ objectSpawn: { entityId: 18, streamEpoch, combatTelegraph: { generation } } })
  }
  const attack = (streamEpoch: number, generation: string) => dispatch({ combatTelegraph: {
    entityId: 18, streamEpoch, state: {
      generation, revision: 1, executionGeneration: 1, active: true,
      totalTicks: 10, tickDurationMs: 100, serverTimeMs: 1000, range: 12, angle: 1,
    },
  } })

  enter(1, '1:4294967297')
  attack(1, '1:4294967297')
  assert.equal(game.entities.get(18)?.combatTelegraph?.active, true)
  enter(2, '0:4294967297')
  attack(1, '0:4294967297')
  attack(2, '1:4294967297')
  assert.equal(game.entities.get(18)?.combatTelegraph?.active, false)
  assert.equal(rendered.mock.callCount(), 1)
  attack(2, '0:4294967297')
  attack(2, '0:4294967297')
  assert.equal(game.entities.get(18)?.combatTelegraph?.active, true)
  assert.equal(rendered.mock.callCount(), 2)
  game.setPlayerLeaveWorld()
})
