<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import GameWindow from './GameWindow.vue'
import AppButton from './AppButton.vue'
import ActionIcon from './ActionIcon.vue'
import { useActionPresentation } from '@/composables/useActionPresentation'
import { gameActionHotbarId, HEARTH_RETURN_ACTION } from '@/game/hud/actionCatalog'
import { useGameStore } from '@/stores/gameStore'
import { useActionCooldownStore } from '@/stores/actionCooldownStore'
import { sendActivateAction, sendStandUp } from '@/network'

const game = useGameStore()
const clock = useActionCooldownStore()
const actions = useActionPresentation()
const travelId = gameActionHotbarId(HEARTH_RETURN_ACTION)
const travel = computed(() => actions.presentation(travelId))
const returning = computed(() => game.gameActionState.actionId === HEARTH_RETURN_ACTION &&
  game.gameActionState.phase === 'executing')

function returnHome() {
  if (!game.isInGame || game.playerStats.isKnockedOut || !game.playerStats.isLying ||
      !game.playerStats.canStandUp || returning.value || !actions.canActivate(travelId)) return
  actions.activate(HEARTH_RETURN_ACTION, sendActivateAction)
}

const sampledTime = ref(clock.serverNow())
const timer = setInterval(() => { sampledTime.value = clock.serverNow() }, 100)
onUnmounted(() => clearInterval(timer))
const secondsLeft = computed(() => sampledTime.value > 0
  ? Math.max(0, Math.ceil((game.playerStats.koUntilMs - sampledTime.value) / 1000))
  : null)
</script>

<template>
  <GameWindow :id="-60" title="Knockout" :inner-width="268" :inner-height="104"
              :closable="false" :center-on-open="true" :persist-position="false">
    <template v-if="game.playerStats.isKnockedOut">
      <p v-if="secondsLeft === null">Synchronizing time…</p>
      <p v-else-if="secondsLeft > 0">Knockout: {{ secondsLeft }} s</p>
      <p v-else>Waiting for server confirmation…</p>
    </template>
    <template v-else-if="game.playerStats.isLying">
      <p>You are lying down.</p>
      <div class="recovery-actions">
        <AppButton size="sm" :disabled="!game.playerStats.canStandUp" @click="sendStandUp">Stand Up</AppButton>
        <AppButton v-if="travel.available" size="sm" variant="secondary"
                   :disabled="!game.playerStats.canStandUp || returning"
                   :aria-disabled="travel.coolingDown || undefined" :title="travel.tooltip"
                   @click="returnHome">
          <ActionIcon :action-id="travelId" />
          {{ travel.label }}
        </AppButton>
      </div>
      <progress v-if="returning && game.actionProgress.total > 0" :aria-label="travel.label"
                :value="game.actionProgress.current" :max="game.actionProgress.total" />
    </template>
  </GameWindow>
</template>

<style scoped>
p { margin: 6px 0 12px; }
.recovery-actions { display: flex; gap: 8px; justify-content: center; }
.recovery-actions button {
  min-height: 44px;
  padding: 4px 8px;
  gap: 4px;
  text-transform: none;
  letter-spacing: normal;
  line-height: 1.2;
  text-wrap: balance;
}
.recovery-actions button:first-child { white-space: nowrap; }
.recovery-actions button:disabled { opacity: 1; color: #e1e1e1; background: #444b43; }
.recovery-actions [aria-disabled="true"] { cursor: not-allowed; color: #b2b9b0; }
progress { display: block; width: 100%; height: 8px; margin-top: 8px; accent-color: #91d26a; }
</style>
