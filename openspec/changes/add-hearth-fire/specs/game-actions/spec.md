## MODIFIED Requirements

### Requirement: Activation and active state are server-owned

The client SHALL request menu and hotbar actions by ID and use the separate carry shortcut for secondary map-click put-down. The server SHALL check existence, skill, equipment, handler state and affordability of one execution. Only the server's action ID, phase and optional cursor SHALL define active state. A valid attempt at another gameplay action SHALL interrupt Hearth return before cooldown or eligibility checks.

#### Scenario: Publish a stable activation
- **WHEN** an eligible action is activated
- **THEN** a target action SHALL begin selecting and a none action SHALL execute once immediately
- **AND** a timed cycle SHALL publish executing when it starts, while a synchronous untimed transition SHALL publish its stable phase without transient executing
- **AND** the client SHALL NOT infer armed state from a cursor ID

#### Scenario: Toggle a selection or replace existing work
- **WHEN** a player activates the selected action again
- **THEN** the server SHALL toggle selection off
- **WHEN** a different action is requested during selection, approach, execution or cooldown wait and its cooldown permits activation
- **THEN** the server SHALL cancel previous work and action-owned movement without a stamina charge before attempting the replacement
- **AND** a failed replacement SHALL leave the player idle

#### Scenario: Report a rejection
- **WHEN** the server rejects activation
- **THEN** it SHALL issue a mini-alert without starting the requested action or refreshing the action list
- **AND** interrupted Hearth return SHALL NOT resume, transfer or start cooldown

#### Scenario: Arm lift
- **WHEN** a player activates lift while eligible
- **THEN** the server SHALL enter selecting for lift and send the lift cursor

#### Scenario: Action without target
- **WHEN** a player activates an eligible none action
- **THEN** the server SHALL start exactly one execution without entering target selection or showing a target cursor

#### Scenario: Untimed approach does not send a transient state
- **WHEN** an untimed targeted action accepts a click and immediately starts an approach
- **THEN** the server SHALL send approaching without first sending executing for that click

#### Scenario: Switch during a cycle
- **WHEN** a player activates another action during an active timed cycle or action-owned approach
- **THEN** the server SHALL cancel the old work without a stamina charge, stop its approach movement, and attempt the new action

#### Scenario: Rejected activation does not change the catalog
- **WHEN** a player activates lift_down without carrying an object
- **THEN** the server SHALL send a mini-alert, SHALL leave the player without a newly armed action, and SHALL NOT send an action-list refresh

#### Scenario: Repeatable action waits for stamina
- **WHEN** a repeatable target action is armed and stamina becomes insufficient for another attempt
- **THEN** the action SHALL stay selecting with its cursor, and the next target click SHALL alert without an effect or action stamina charge

#### Scenario: Cooling-down other action interrupts Hearth return
- **WHEN** a valid activation request for another gameplay action reaches the server during Hearth return and that requested action is cooling down
- **THEN** Hearth return SHALL cancel before the cooldown rejection, the requested action SHALL NOT start, and return SHALL neither resume nor start its cooldown

#### Scenario: Unavailable other action interrupts Hearth return
- **WHEN** a player progressing Hearth return attempts another gameplay action whose skills, equipment, stamina, carry state, or handler conditions are not satisfied
- **THEN** return SHALL cancel before eligibility rejection, no return transfer SHALL occur, and the server SHALL retain the requested action's ordinary rejection response

#### Scenario: Cooling-down request preserves an unrelated active action
- **WHEN** a player with an active gameplay action other than Hearth return requests another action that is cooling down
- **THEN** the requested activation SHALL be rejected without replacing the existing active action

### Requirement: Manual directional movement preserves selection and interrupts execution
Fresh valid nonzero directional input SHALL preserve selection without choosing a target. Accepted input SHALL interrupt approach or execution before movement via the normal cancellation lifecycle. Only active Hearth return SHALL be canceled before checking movement restrictions, even if movement is denied. Invalid, expired, stale or obsolete-session input, releases and unchanged refreshes SHALL NOT interrupt work.

#### Scenario: Discard unfinished work
- **WHEN** a fresh direction interrupts an attempt even against a wall
- **THEN** the server SHALL stop the action-owned approach and discard unfinished cycles and effects without charging action stamina or refunding movement stamina
- **AND** late callbacks SHALL NOT affect the interrupted attempt or any newer one

#### Scenario: Reposition while selecting
- **WHEN** the player holds an object- or tile-target action in selecting phase and presses WASD
- **THEN** the player SHALL move while the same action remains selecting, ready for an actual target click

#### Scenario: Interrupt target approach
- **WHEN** the player presses WASD during an action-owned approach
- **THEN** the approach and attempt SHALL end before directional movement begins, with no effect or action stamina charge for the incomplete attempt

#### Scenario: Interrupt an executing cycle
- **WHEN** the player presses WASD during a timed action, including while the requested direction is blocked by collision
- **THEN** the unfinished cycle SHALL be canceled and SHALL not grant its effect on that tick or from a late completion

#### Scenario: Context or crafting cycle
- **WHEN** accepted manual movement interrupts an active context/crafting cycle
- **THEN** its existing cancellation lifecycle SHALL end unfinished work and clear associated link state without granting a partial result

#### Scenario: Rejected movement does not cancel
- **WHEN** directional input is invalid, stale, or prohibited by current movement restrictions
- **THEN** the existing action SHALL remain governed by its own validation and cancellation rules

#### Scenario: Lying movement attempt interrupts Hearth return
- **WHEN** a character progressing Hearth return while lying after knockout sends fresh valid nonzero directional input for its current session
- **THEN** return SHALL cancel before the lying-state movement rejection, the character SHALL remain at its original position, and no return cooldown SHALL start

#### Scenario: Restricted movement interrupts only Hearth return
- **WHEN** fresh valid nonzero directional input is rejected for stun, stamina, energy, or carry-related movement restrictions during Hearth return
- **THEN** return SHALL cancel without granting the rejected movement, while the same restrictions SHALL retain existing interruption behavior for other gameplay actions

#### Scenario: Invalid or retired direction preserves Hearth return
- **WHEN** malformed, stale, expired, wrong-session, release, or unchanged-refresh directional input reaches a character progressing Hearth return
- **THEN** that input SHALL NOT cancel return or create movement

### Requirement: Independent persisted action cooldowns

Menu actions MAY define a non-negative integer `cooldown` in milliseconds (zero or absent disables it). The server SHALL start a per-character, per-action deadline only at successful completion when costs commit. Cooldown SHALL block activation, armed target attempts and direct server attempts without replacing current state, except that a request for a different gameplay action SHALL first interrupt active Hearth return.

#### Scenario: No cost before success
- **WHEN** an attempt selects, approaches, progresses, fails, is rejected or is canceled before completion
- **THEN** that attempt SHALL NOT start cooldown

#### Scenario: Automatic repeat waits for a completed cycle
- **WHEN** a cycle succeeds with a positive cooldown
- **THEN** the next cycle SHALL retain target and generation in `cooldown_wait` for the full cooldown without execution animation, progress or stamina charge
- **AND** resumption SHALL revalidate requirements, target and position
- **AND** cancellation SHALL prevent resumption and preserve the completed cycle's deadline

#### Scenario: Carry cooldowns across sessions
- **WHEN** the server saves or restores a character
- **THEN** ordinary saves SHALL include cooldown start and expiry and restore them across sessions and orderly restarts, counting offline time toward expiry
- **AND** reattachment SHALL retain runtime deadlines and transfer or rollback SHALL carry the current snapshot
- **AND** abrupt crashes SHALL retain ordinary character-save durability

#### Scenario: Successful completion starts the action cooldown
- **WHEN** a character successfully completes an action with a positive cooldown
- **THEN** the server SHALL start that character's cooldown for that action at the same commit point as its action costs
- **AND** new attempts of that action SHALL remain blocked until the deadline expires

#### Scenario: Interrupting return does not charge a cooldown
- **WHEN** an attempt to start a different cooling-down gameplay action cancels Hearth return before successful transfer
- **THEN** no Hearth-return cooldown SHALL start, and the requested action's existing cooldown deadline SHALL remain unchanged

### Requirement: Universal action icon presentation

All client action icons SHALL use `ActionIcon`, shared presentation and one session clock with server timestamps. Cooldown SHALL block mouse, touch and keyboard activation while preserving dragging, tooltips, cancellation and clearing slots. During Hearth return an attempted activation of another cooling-down action SHALL still convey cancellation intent. Other presentation and activation behavior SHALL remain unchanged.

#### Scenario: Reveal an icon during cooldown
- **WHEN** an action is cooling down
- **THEN** the dark overlay SHALL clear clockwise from 12 o'clock in proportion to elapsed time on the Actions dropdown, duplicate hotbar slots and icons mounted mid-cooldown
- **AND** no icon SHALL use a per-icon timer or infer a cooldown from a click

#### Scenario: Duplicate icons share cooldown progress
- **WHEN** an action is cooling down and its icon appears in the Actions dropdown and multiple hotbar slots
- **THEN** every icon SHALL show the same proportional cooldown overlay from the shared clock and server-owned timestamps
- **AND** activation SHALL remain blocked while dragging, tooltips, cancellation and hotbar clearing remain available

#### Scenario: Locally blocked activation still interrupts return
- **WHEN** a user progressing Hearth return attempts mouse, touch, or keyboard activation of another gameplay action whose icon is cooling down
- **THEN** the client SHALL convey cancellation so the server cancels Hearth return, SHALL NOT start the cooling-down action, and SHALL NOT infer a new return cooldown

#### Scenario: Non-activation icon interaction preserves return
- **WHEN** a user progressing Hearth return drags an action icon, views its tooltip, focuses it without activation, or clears a hotbar slot
- **THEN** that interaction SHALL NOT cancel return or activate the action

## ADDED Requirements

### Requirement: Hearth-return interruption applies to shared gameplay ingress
While Hearth return progresses, valid attempts to start another gameplay action or fresh manual movement SHALL cancel it before eligibility checks. This SHALL include context execution, crafting, building, carry attempts, and movement clicks. Chat and personal-window opening SHALL not cancel it. Cancellation SHALL discard unfinished return work without transfer or cooldown. Malformed, stale, expired, or wrong-session input SHALL have no cancellation effect.

#### Scenario: Rejected execution requests interrupt return
- **WHEN** a valid context-action selection, crafting execution, or building execution request is made during Hearth return and ordinary gameplay validation rejects it
- **THEN** return SHALL already be canceled, the request SHALL retain its ordinary rejection behavior, and no old return completion SHALL transfer the player or start its cooldown

#### Scenario: Rejected carry attempt interrupts return
- **WHEN** a valid direct put-down attempt is made during Hearth return and ordinary placement or carry eligibility rejects it
- **THEN** return SHALL cancel before rejection while valid carry state and the normal placement error SHALL be preserved

#### Scenario: Ground movement without displacement interrupts return
- **WHEN** a valid ordinary primary ground click requests movement during Hearth return but collision, lying, stun, movement affordability, or an unchanged destination prevents displacement
- **THEN** return SHALL cancel before movement eligibility or displacement and the same click SHALL retain ordinary routing without granting forbidden movement

#### Scenario: Invalid input cannot interrupt return
- **WHEN** malformed, stale, expired, wrong-session, or unsupported-button input reaches a character progressing Hearth return
- **THEN** that input SHALL NOT cancel return, move the character, or consume pending administrator state

#### Scenario: Chat and personal windows preserve return
- **WHEN** a character progressing Hearth return sends chat or opens a personal window without requesting another gameplay action
- **THEN** those operations SHALL NOT cancel return or restart its progress

#### Scenario: Administrator-consumed clicks remain isolated
- **WHEN** a pending administrator command consumes a valid primary map click during Hearth return without requesting ordinary gameplay movement or another gameplay action
- **THEN** the click SHALL retain its existing administrator routing and SHALL NOT additionally cancel return through the ordinary movement rule

#### Scenario: Unrelated gameplay ingress retains its behavior
- **WHEN** the same gameplay or movement request reaches a player without active Hearth return
- **THEN** the existing action interruption, rejection, movement, and interaction rules SHALL remain unchanged
