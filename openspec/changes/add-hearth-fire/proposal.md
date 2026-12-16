# Proposal

## Why

Origin needs a personal home and an interruptible way to return to it, integrated with permanent death and existing building, action, transfer, and persistence mechanisms. The approved decisions in `docs/features/hearth_fire.md`, Part 2, define the feature without importing unrelated Haven & Hearth systems. Runtime state is authoritative: construction and ownership change immediately in the owning world, and Hearth reads and saves run synchronously under the owning surface shard lock. The database is assumed available; a Hearth database error must stop the entire server, without SQL retries or error-recovery logic. The preceding account-scoped REST character DELETE preserves its HTTP 500 response on SQL failure. Small crash rollback and partial checkpoints are acceptable; lossless durability is not a goal.

## What Changes

- New characters enter the world without a hearth. Character creation, login, reconnect, and missing ownership never create one automatically; a character obtains their first eternal, fuel-free, green `Hearth Fire` through ordinary construction.
- Add immediate-access manual construction from two branches, at two seconds and eight stamina per branch. The actual finisher becomes the owner of their first hearth or replaces their existing home; unlimited unfinished sites remain allowed.
- Enforce one active hearth per character in the database. Completing another hearth converts the old one in place into an ordinary unlit campfire; permanent death does the same and removes the active association. Death marks PendingTerminal immediately, then finishes conversion and saving after source unlock under the surface lock before the current update/attachment call returns. REST deletion holds the surface lock across the account-scoped soft delete and synchronous cleanup before HTTP 204; no-op deletion does not touch ownership.
- Finalize construction, select the actual finisher, and change runtime ownership in the same surface-shard execution, then save the final objects and association before reporting success. All Hearth reads and transactions use five-second contexts on that owning path; no Hearth save queue, retry or asynchronous acknowledgment is introduced.
- Add a 1x1-tile hearth with surface-only construction completion, passable only to its owner and solid to other players and animals, immune to damage and removal, and not liftable. Disallow intersecting construction and manual put-down even by the owner through one generic bounded collider check at request and final placement on every layer; forced lifecycle drops require separate work. Reuse standard build admission over the full result footprint with recipe `disallowedTiles: [1, 3, 50, 53, 56, 255]`; preserve ordinary build timing without an additional final terrain recheck or placement layer policy.
- Add `Travel to Hearth Fire` to the existing Actions menu: five-second interruptible progress, zero stamina, and an existing persisted six-minute cooldown only after successful transfer. Allow underground and cross-layer origins, carried objects, and lying after knockout; successful post-knockout travel stands the character.
- Cancel travel on movement commands, any other gameplay-action attempt even if rejected, any damage, combat, swimming, or disconnect. Keep chat and personal-window opening non-interrupting. Resolve the current active hearth immediately before travel and reject a blocked exact destination without nearby fallback.
- Add the same action beside `Stand Up` after knockout ends. For ordinary login only, try saved position, current hearth if one exists, a location near the saved position, then existing random-spawn fallback. Preserve live-body reattachment and ordinary spawning for characters without a hearth.
- Expose a linked text window with the owner's name and the age of their most recent received ping.
- Show `skull_smoke` for two seconds to observers of a permanent character death or a live Hearth converted and saved on replacement or owner death. REST deletion, orphan repair and later visibility remain silent.
- **BREAKING:** deployment requires the new database schema and the project owner's planned clean database. There is no legacy-character backfill or compatibility path; this change does not perform the database cleanup.

## Capabilities

### New Capabilities

- `hearth-fire`: Construction-only personal hearth acquisition and replacement, ownership, placement and collision rules, ordinary return, login fallback, post-knockout access, and permanent-death lifecycle.

### Modified Capabilities

- `game-actions`: Narrow Hearth-return interruption rules at input admission, including rejected or cooling-down other-action attempts and movement commands that produce no movement; preserve unrelated action rules and success-only shared cooldowns.
- `client-particle-fx`: Reusable finite world-event effects and observer delivery, including two-second skull smoke and a narrow distinction between unlit campfires' lack of continuous smoke and conversion-event smoke.

## Impact

- The ownership migration `000007_character_hearth.up.sql` and activity migration `000008_character_last_ping.up.sql` are reflected in the canonical schema and generated queries. Construction, login, pre-activation normalization, terminal cleanup and lazy repair share the runtime index. Ordinary character, chunk, inventory and corpse saves remain independent.
- Server: login fallback to an existing home, synchronous build completion and replacement, player transfer, health/death and terminal character-delete cleanup, action ingress and cooldown commits, collider filtering, put-down placement, object restore, and event-time visibility delivery. Hearth owns its process-lifetime runtime ownership index and synchronous SQL policy. Known runtime state wins over loaded data; the short index mutex permits cross-layer terminal notification without holding it during I/O. Narrow registered hooks and current lifecycle helpers keep Hearth fields and key branches out of shared core code; no new general mutation-lock system, lifecycle coordinator, or global shutdown barrier is introduced. Existing character-deletion authorization and policy remain unchanged.
- Client: existing action/progress/cooldown presentation, knockout window, world-position FX dispatch and cleanup, hearth assets, and a shared skull-smoke preset. Existing `exp_gain` and continuous campfire smoke retain their behavior.
- Reuse the existing action messages. The linked text form uses `S2C_CustomWindow` and `S2C_CustomWindowClosed`. The additive `S2C_Fx.stream_epoch` field 3 preserves fields 1 and 2.
- No new dependencies, inheritance, Hearth Secret/kin, claims, scent/Red-Handed, Thingwall, Travel Weariness, fuel lifecycle, online-status indicator, removal action or minimap work. The verification record in `tasks.md` includes the cost of synchronous I/O across layers and index growth with characters encountered during the process lifetime.
