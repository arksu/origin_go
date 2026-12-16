# Hearth Fire Spec Delta

## Purpose

Let characters acquire a personal home through construction, with authoritative runtime ownership, synchronous Hearth reads and saving, independent lifecycle checkpoints, protected world presence, and interruptible travel that respects permanent death and normal world-entry recovery.

## ADDED Requirements

### Requirement: One active hearth belongs to one character

An active hearth SHALL belong to one character, not an account. The database SHALL enforce at most one active hearth per character and at most one owner per hearth object. Unfinished construction sites SHALL NOT count as active hearths or reserve ownership.

#### Scenario: Database rejects duplicate ownership
- **WHEN** a write would associate two active hearths with one character or one hearth with two characters
- **THEN** the database SHALL reject the duplicate association

#### Scenario: Many unfinished sites
- **WHEN** a character has an active hearth and starts several hearth construction sites
- **THEN** all otherwise-valid sites SHALL be allowed and the active home SHALL remain unchanged

### Requirement: Characters acquire hearths only through construction

A newly created character SHALL enter the world without an active hearth. Character creation, first entry, later login, reconnect, and the absence of an active home SHALL NOT create a hearth automatically. First entry SHALL use ordinary player spawn eligibility without imposing Hearth-specific footprint or terrain requirements. Completing construction SHALL be the only gameplay mechanism for acquiring the first or a subsequent active hearth.

#### Scenario: First entry has no home
- **WHEN** a new character enters the world for the first time
- **THEN** the character SHALL spawn normally without a Hearth object or active home association
- **AND** return SHALL remain unavailable until that character finishes a hearth

#### Scenario: Player spawn does not require a hearth-sized area
- **WHEN** an ordinary spawn candidate is valid for the player but would not fit a Hearth footprint
- **THEN** Hearth requirements SHALL NOT reject that player spawn

#### Scenario: Login without a home does not create one
- **WHEN** a character without an active hearth logs in or reconnects, including after a server restart
- **THEN** no hearth or active home association SHALL be created by world entry

### Requirement: Manual construction is available immediately

All characters SHALL be able to construct a hearth without a skill or discovery prerequisite. The recipe SHALL require exactly two branches and no other materials. Other characters SHALL be allowed to contribute materials and construction work under the existing cooperative building rules.

#### Scenario: New character starts a hearth
- **WHEN** a new character selects hearth construction at a valid location
- **THEN** no additional skill or discovery SHALL be required and the site SHALL require two branches

#### Scenario: Helpers contribute
- **WHEN** several characters contribute to a hearth site
- **THEN** their valid material and work contributions SHALL advance the same shared site

### Requirement: Construction charges each worker for their branches

Processing one branch SHALL take two seconds and cost eight stamina through ordinary construction mechanics. One worker processing both branches SHALL require four seconds of work and sixteen stamina. Cooperative work SHALL accelerate completion normally, with each worker paying only for the branches they process.

#### Scenario: Solo construction
- **WHEN** one character processes both branches without interruption
- **THEN** work SHALL total four seconds and sixteen stamina

#### Scenario: Shared costs
- **WHEN** two builders each process one branch
- **THEN** each builder SHALL spend eight stamina

### Requirement: The actual finisher receives the hearth

Ownership SHALL be determined by the character successfully processing the final required branch, not the site initiator or material provider. The same runtime operation SHALL immediately make the completed object that finisher's first or replacement home. There SHALL be no paid completed site awaiting a database result. Finishing another character's site SHALL NOT change the initiator's home.

#### Scenario: Finisher acquires their first home
- **WHEN** a character with no active hearth successfully completes a hearth site
- **THEN** the completed site's object SHALL immediately become that finisher's active hearth in runtime and the same call SHALL save construction before returning success
- **AND** the character SHALL remain at their current position

#### Scenario: Helper finishes an offline initiator's site
- **WHEN** a helper completes a site placed by another character who is offline
- **THEN** the helper SHALL receive the new hearth and only the helper's previous hearth SHALL be replaced

#### Scenario: Initiator already died
- **WHEN** a living helper finishes a site whose initiator permanently died
- **THEN** the result SHALL be the helper's active hearth, not an ordinary campfire

#### Scenario: Two helpers reach the last branch
- **WHEN** two helpers attempt to process a site's last branch during the same server tick
- **THEN** only the first successful final cycle SHALL assign ownership and pay that cycle's cost
- **AND** the other attempt SHALL NOT re-finalize the object or replace its owner

### Requirement: Hearth policy remains feature-owned

Hearth ownership, construction completion policy, and persistence SHALL belong to the Hearth module and integrate through ordinary behavior capabilities and narrow generic hooks. Shared build, action, and object state SHALL NOT contain Hearth-specific fields or key branches. Construction SHALL NOT persist pending finisher metadata or require replay of a completed-site transition.

#### Scenario: Construction saves ordinary progress
- **WHEN** an unfinished Hearth site or an ordinary construction site is saved
- **THEN** its generic build progress SHALL contain no Hearth finisher field or feature-owned pending-completion sidecar

#### Scenario: Completed site is not a durable intermediate state
- **WHEN** a successful final branch is processed and an object snapshot is taken afterward
- **THEN** the snapshot SHALL represent the resulting Hearth rather than a fully processed site waiting for a database result

### Requirement: Replacement converts the previous hearth in place

Completing a new hearth SHALL atomically change runtime ownership and convert the previous hearth, if any, into an ordinary unlit campfire. The previous object's identity and position SHALL remain unchanged, whether its chunk is active or cached. An unloaded old object SHALL be reconciled before becoming visible again. Ordinary campfire rules SHALL then apply; lighting it SHALL NOT restore personal-hearth ownership.

#### Scenario: New home becomes active
- **WHEN** a character completes a new hearth while owning one elsewhere
- **THEN** the new hearth SHALL be the only active home and the old object SHALL remain at its old position as an unlit campfire

#### Scenario: Old campfire is lit
- **WHEN** somebody later lights that ordinary campfire
- **THEN** it SHALL behave as a campfire and SHALL NOT become a personal hearth again

#### Scenario: Previous home is unloaded
- **WHEN** a character successfully completes a replacement while the previous home's chunk is unloaded
- **THEN** only the new home SHALL be active in runtime
- **AND** loading the previous object SHALL expose an ordinary unlit campfire, not restore the old home

### Requirement: Permanent death clears the active home

Permanent death SHALL immediately mark the owner PendingTerminal and make its runtime home ineligible. After releasing the source lock, the update or attachment SHALL synchronously revoke the latest association and save an ordinary unlit campfire under the surface lock before returning, even for cross-layer death. Conversion SHALL NOT require activation, nested shard locks or another tick.

#### Scenario: Limit the scope of terminal saving
- **WHEN** a death requires Hearth loading and saving
- **THEN** each operation SHALL use a five-second context without requiring atomic corpse and character persistence
- **AND** death SHALL NOT add Hearth inheritance or descendant spawning

#### Scenario: Death before acquiring a home
- **WHEN** a character permanently dies without an active hearth
- **THEN** ordinary terminal character cleanup SHALL proceed without a Hearth conversion or creation
- **AND** known NoHome SHALL become Terminal without Hearth database or chunk access

#### Scenario: Death underground
- **WHEN** a character permanently dies underground while its hearth is on the surface
- **THEN** no active runtime home SHALL remain for that character immediately
- **AND** the surface world's execution path SHALL convert the old hearth into an ordinary unlit campfire
- **AND** the source call and its shard-manager update SHALL wait for Hearth cleanup and commit

#### Scenario: Death with an unloaded hearth
- **WHEN** permanent death occurs while the hearth is not loaded by any player
- **THEN** its runtime ownership SHALL become ineligible immediately and its conversion and synchronous save SHALL execute through the surface owner
- **AND** later loading during that server run SHALL not restore an active hearth or expose its old green flame

#### Scenario: Persistence is delayed during death
- **WHEN** a character permanently dies while database saving is delayed
- **THEN** terminal notification SHALL make runtime ownership ineligible before the owning Hearth save
- **AND** the current update or attachment call SHALL wait for the synchronous Hearth operation without retaining a living character or adding a corpse persistence barrier

#### Scenario: Shutdown overlaps attachment death
- **WHEN** server shutdown begins while an admitted login or transfer is completing permanent death
- **THEN** shutdown SHALL wait for the full owning call, including Hearth loading and saving, before stopping any shard's chunk manager
- **AND** a valid unloaded home SHALL remain loadable until terminal completion finishes

#### Scenario: The saved home no longer has a convertible object
- **WHEN** the current home source is missing, deleted, changed or quarantined
- **THEN** cleanup SHALL remove only the matching association and SHALL NOT recreate or overwrite that object

#### Scenario: Death arrives after an admitted construction completion
- **WHEN** an already admitted final construction cycle replaces the home after PendingTerminal is marked
- **THEN** surface completion SHALL revoke and convert the latest home
- **AND** repeated terminal completion SHALL perform no additional save

### Requirement: Terminal deletion cannot orphan an active hearth

REST character deletion SHALL perform account-scoped soft deletion and Hearth cleanup in one surface critical section. Only one confirmed deletion SHALL mark ownership terminal, convert the Hearth to an ordinary unlit campfire and synchronously save before HTTP 204. Zero rows SHALL return 204 without touching ownership. A saved link to a deleted character SHALL NOT restore a home.

#### Scenario: Preserve existing deletion policy
- **WHEN** a character is deleted through REST
- **THEN** authorization and online-deletion policy SHALL remain unchanged
- **AND** cleanup SHALL NOT disconnect a player, remove an online body, create a corpse or emit death FX

#### Scenario: Offline character is explicitly deleted
- **WHEN** an authorized character deletion removes an offline owner who has an active hearth
- **THEN** runtime ownership SHALL be revoked and the hearth SHALL be converted through its owning world
- **AND** the surface owner SHALL perform Hearth reads and cleanup saving synchronously with five-second contexts without fabricating a character death event

#### Scenario: Offline ownership is unknown after deletion
- **WHEN** a confirmed REST deletion has Unknown runtime ownership
- **THEN** cleanup SHALL read the saved association with an independent five-second context, joining the object by both region and ID without filtering out the deleted owner
- **AND** a valid home SHALL use existing terminal conversion, an absent association SHALL become Terminal without conversion, and an unavailable or invalid source SHALL receive exact association-only cleanup
- **AND** known CurrentHome, NoHome and Terminal SHALL retain runtime authority without this lookup; lazy repair SHALL NOT revisit invalid links hidden by known NoHome

#### Scenario: Deletion overlaps admitted construction
- **WHEN** REST deletion overlaps an already admitted Hearth completion
- **THEN** the surface lock SHALL order the whole construction save before the soft delete and cleanup of its latest home, or order deletion before construction refusal
- **AND** REST SHALL NOT commit a soft delete outside this critical section

#### Scenario: The delete statement fails
- **WHEN** the account-scoped character DELETE returns a database error
- **THEN** REST SHALL preserve HTTP 500 and SHALL NOT start Hearth cleanup without confirmation of deletion
- **AND** later Hearth lookup or cleanup errors SHALL retain the fatal policy

#### Scenario: Request cancellation or shutdown overlaps cleanup
- **WHEN** a confirmed deletion is completing Hearth cleanup
- **THEN** request cancellation SHALL NOT interrupt cleanup and HTTP success SHALL wait for its save
- **AND** the surface lock SHALL keep its chunk manager available until cleanup finishes
- **AND** a request acquiring the lock after the shard entered Stopping SHALL refuse before executing the delete statement

### Requirement: Hearth placement uses standard build tile rules

A Hearth SHALL have identical one-tile square construction and collision bounds. Standard build admission SHALL check the full result collider against `disallowedTiles: [1, 3, 50, 53, 56, 255]` (DeepWater, ShallowWater, Swamp1/2/3, Void), allowing other known tiles. It SHALL preserve ordinary build timing without a new placement-layer policy or final terrain check. Hearth completion SHALL remain surface-only.

#### Scenario: Allowed terrain
- **WHEN** the full footprint occupies loaded known tiles outside the recipe's forbidden list
- **THEN** tile eligibility SHALL allow placement

#### Scenario: Footprint touches forbidden terrain
- **WHEN** any part of the footprint overlaps a forbidden tile
- **THEN** placement admission SHALL be rejected even if the anchor itself is valid

#### Scenario: Footprint touches unavailable chunk data
- **WHEN** any tile required for the footprint is unavailable
- **THEN** placement admission SHALL be rejected without creating pending placement or phantom

#### Scenario: Exact footprint boundary
- **WHEN** the collider's maximum edge exactly touches an adjacent tile boundary
- **THEN** that adjacent tile SHALL NOT be included in the footprint check

### Requirement: Only the owner passes through the hearth

The owner SHALL be able to walk through their active hearth. Other players and animals SHALL collide with it. Owner passage SHALL also apply to authoritative player spawn and return checks without disabling collisions with unrelated objects.

#### Scenario: Owner and non-owner movement
- **WHEN** the owner and another player attempt to cross the hearth footprint
- **THEN** the owner SHALL pass and the other player SHALL be blocked

#### Scenario: Animal attempts to cross
- **WHEN** an animal attempts to cross the hearth footprint
- **THEN** the hearth SHALL block that animal

#### Scenario: Unrelated obstacle at the home
- **WHEN** the owner's destination also overlaps an unrelated solid obstacle
- **THEN** ignoring the owner's hearth SHALL NOT ignore that obstacle

### Requirement: The hearth footprint stays reserved against placement

Construction and manual put-down on all layers SHALL reject overlap anywhere in the placed footprint with an active Hearth, including the owner's. Both SHALL check admission and final application using the same bounded live collider query, independent of behavior or passage permission. Logout, death and failed-transfer forced drops are outside this manual placement rule.

#### Scenario: Check a carried object's complete footprint
- **WHEN** a player requests put-down or the server is about to restore the carried object's runtime
- **THEN** it SHALL use the saved original collider and masks, or for colliderless objects the optional finite positive `lift.placementSize` (log_x 24×6, log_y 6×24 world units, default 2×2, Layer/Mask 1)
- **AND** this override SHALL NOT affect pickup, movement collision or approach phantoms

#### Scenario: Check the current construction result
- **WHEN** admitting construction before creating pending or phantom state, or completing placement before allocating an ID or creating a site
- **THEN** the server SHALL resolve the current result definition at each check and use its collider and masks
- **AND** collision SHALL report `BUILD_PENDING_FAILED` and final rejection SHALL cancel the current pending state and phantom normally without allocating an ID or creating a site
- **AND** standard terrain validation SHALL remain admission-only

#### Scenario: Bound each placement query
- **WHEN** either service checks placement
- **THEN** it SHALL reuse its own 4096-handle buffer and limit the spatial query to 1024 cells and 4096 visits
- **AND** it SHALL check loaded live `Transform` and `Collider` pairs with movement-compatible masks, including ordinary objects and construction sites, excluding the actor, the carried object and phantoms
- **AND** exact edge or corner contact SHALL be allowed
- **AND** a missing index or query failure SHALL reject without loading data, preserving existing chunk admission without requiring neighboring chunk readiness or deferred activation

#### Scenario: Construction crosses a hearth boundary
- **WHEN** the owner or another player requests construction whose anchor is outside the hearth but whose result footprint intersects it
- **THEN** placement SHALL be rejected without creating new pending/phantom state

#### Scenario: Ordinary site blocks construction
- **WHEN** construction's result footprint intersects an existing ordinary construction site's compatible collider
- **THEN** placement SHALL be rejected regardless of Hearth ownership

#### Scenario: Construction preview becomes obstructed
- **WHEN** a construction request was accepted but a compatible collider overlaps the result footprint before final placement
- **THEN** final placement SHALL fail with `BUILD_PENDING_FAILED`, clearing the current pending/phantom without allocating an ID or creating a site

#### Scenario: Replaced construction preview receives an older completion
- **WHEN** finalization receives an earlier preview's coordinates or build key that differ from the current pending placement
- **THEN** it SHALL return without creating a site or applying collision refusal and cleanup to the newer preview

#### Scenario: Carried object crosses the boundary
- **WHEN** a player attempts to put down a chest or log whose anchor is outside but footprint intersects the hearth
- **THEN** placement SHALL be rejected and the valid carry state SHALL remain intact

#### Scenario: Hearth appears during approach
- **WHEN** manual put-down was accepted but a Hearth overlaps the target before final application
- **THEN** the current attempt SHALL fail, clearing its pending/phantom while preserving the carried object's runtime and carry state

#### Scenario: Exact contact
- **WHEN** the placed footprint only touches an obstacle's boundary
- **THEN** that contact SHALL NOT reject construction or manual placement

#### Scenario: Hearth conversion retains ordinary collision
- **WHEN** the hearth becomes an ordinary campfire before manual placement finishes
- **THEN** its current collider SHALL still block intersecting placement according to ordinary masks

#### Scenario: Loaded collider extends across a chunk boundary
- **WHEN** a loaded obstacle's anchor lies in another chunk but its collider overlaps the placed footprint
- **THEN** construction or manual placement SHALL be rejected according to ordinary masks

#### Scenario: Stale put-down completion
- **WHEN** an older put-down attempt completes after a newer generation has started
- **THEN** the newer attempt and its phantom SHALL remain unchanged

### Requirement: Active hearths are eternal and protected

An active hearth SHALL burn permanently without fuel. It SHALL be immune to all damage, including owner damage, and SHALL offer no destruction or removal action to anyone. It SHALL NOT be liftable or directly movable. Replacement and terminal-owner conversion SHALL be its supported lifecycle transitions.

#### Scenario: Damage and removal attempts
- **WHEN** the owner or another character attempts to damage, remove, or lift an active hearth
- **THEN** the hearth SHALL remain unchanged and active

#### Scenario: No fuel maintenance
- **WHEN** time passes or the owner disconnects
- **THEN** the hearth SHALL continue burning without consuming fuel

### Requirement: Hearth appearance does not reveal owner status

The world object SHALL be named `Hearth Fire`, without the owner's name, and SHALL always show green flame regardless of online status. No last-login indication or hearth minimap marker SHALL be added for the owner or other players. The linked text window MAY show the owner's last received ping as specified below; it SHALL NOT indicate whether the owner is currently online.

#### Scenario: Owner goes offline
- **WHEN** the owner disconnects while other players see the hearth
- **THEN** its name and green flame SHALL remain unchanged and no online-status indicator SHALL appear

#### Scenario: Minimap remains unchanged
- **WHEN** the owner's or another player's hearth enters the minimap area
- **THEN** no hearth marker SHALL be displayed

### Requirement: Linked hearths expose a reusable text window

Any player MAY inspect an active Hearth. RMB SHALL select its single `open` action without a menu via normal approach and link validation. Only after validating both live handles, current ownership and their exact link SHALL the server send a `Hearth Fire` snapshot with `Owner` then `Last seen at`. Opening SHALL work for offline owners without SQL or push updates.

#### Scenario: Source the owner's identity and activity
- **WHEN** constructing or loading a home
- **THEN** the server SHALL copy the finisher's appearance name or `character.name` from the existing ownership queries, preserving known runtime metadata
- **AND** login and existing single and batched ownership reads SHALL hydrate `character.last_ping_at` without replacing newer received pings
- **AND** the mutex-protected character index SHALL retain pings separately from homes through construction, replacement, reconnect and cross-layer play
- **AND** receiving a ping SHALL require no ECS access or shard lock
- **AND** the initial schema SHALL include nullable `character.last_ping_at` without further protocol or renderer changes

#### Scenario: Display elapsed time since a received ping
- **WHEN** a window opens
- **THEN** the server SHALL compare the latest saved or received ping with the current tick's wall Unix milliseconds, independently of disconnect time
- **AND** missing history SHALL display `Unknown`, future or sub-minute ages `just now`, otherwise whole minutes, hours or days rounded down with singular or plural English units followed by `ago`

#### Scenario: Record a disconnect independently of body removal
- **WHEN** an authenticated session disconnects after stale-session checks
- **THEN** the server SHALL atomically set `is_online=false` and record server wall time without waiting for body removal
- **AND** repeated offline transitions SHALL preserve the timestamp, delayed writes SHALL NOT reduce it and death's offline write SHALL NOT record a disconnect

#### Scenario: Preserve disconnect history across shutdown
- **WHEN** normal shutdown drains network and authentication work
- **THEN** one batch SHALL record shutdown-start wall time for remaining online characters in the region
- **AND** startup online-flag recovery SHALL preserve the previous timestamp because crash time is unknown
- **AND** disconnect and shutdown writes SHALL use independent five-second contexts outside shard locks and log failures without retries or publishing unconfirmed metadata

#### Scenario: Last seen survives offline restoration
- **WHEN** an offline owner's hearth is restored after restart
- **THEN** its window SHALL show the saved last-ping age without a query at open time
- **AND** an owner without recorded history SHALL show `Unknown`

#### Scenario: Old session closes after replacement
- **WHEN** an old session's callback runs after a replacement session owns the character
- **THEN** neither the replacement's online flag nor the last disconnect timestamp SHALL change

#### Scenario: Reopen refreshes the last-seen age
- **WHEN** time passes or a newer ping arrives while the window is open
- **THEN** the current snapshot SHALL remain unchanged
- **AND** reopening SHALL calculate a fresh value

`S2C_CustomWindow` SHALL contain `entity_id`, `stream_epoch`, `title` and ordered `{label, value}` fields. `S2C_CustomWindowClosed` SHALL contain `entity_id` and `stream_epoch`. A `CustomWindowProvider` capability in the existing behavior registry SHALL build the snapshot; `ExecutionDeps` SHALL supply its typed sender. Messages SHALL be serialized immediately on the owning shard path and use the current connection's critical FIFO and epoch. No window registry, reverse index, instance ID, client close command or push-update contract SHALL be introduced.

The existing `LinkSystem` MAY use one optional additional-contact callback when ordinary collision does not confirm the intended or linked target. Hearth SHALL implement it only for the active owner's own hearth, checking live entities and touching/overlapping collider AABBs without allocations or world scans. Existing movement, incapacitation, identity checks and system order SHALL remain authoritative.

The existing layer-filtered `LinkBroken` handler SHALL close windows for behaviors implementing `CustomWindowProvider`. Before a loaded hearth changes into a campfire on replacement or owner death, Hearth SHALL break its links through existing `PlayersByTarget` and `BreakLinkForPlayer`, before removing its behavior.

One client component over `GameWindow` SHALL render server-provided text in order, escape HTML and wrap long values. `gameStore` SHALL retain only the current snapshot. Matching close, target despawn, world exit/entry and connection reset SHALL clear it. Old-epoch messages and closes for another target SHALL NOT alter it. Cross and ordinary Escape SHALL close locally without breaking the server link; another RMB SHALL reopen the window.

#### Scenario: Owner stands at the hearth's center
- **WHEN** the owner uses RMB while already inside or at the exact center of their hearth
- **THEN** the ordinary link path SHALL accept AABB contact and open the window
- **AND** walking through the hearth without interaction intent SHALL NOT open it

#### Scenario: Approach is canceled or blocked
- **WHEN** the player cancels approach, cannot reach the hearth, becomes incapacitated, or the target loses active ownership before execution
- **THEN** no window SHALL open

#### Scenario: Offline owner's hearth is restored
- **WHEN** a saved hearth is loaded after restart while its owner is offline
- **THEN** its existing ownership query SHALL hydrate the name and any linked visitor SHALL see it without another lookup

#### Scenario: Linked hearth converts in place
- **WHEN** replacement or permanent death converts a loaded hearth while visitors are linked
- **THEN** those links SHALL break and their windows SHALL close before the object loses the Hearth behavior

#### Scenario: A different text form uses the same renderer
- **WHEN** a current-epoch snapshot names a workbench and supplies several text fields
- **THEN** the same component SHALL display its title and fields in server order
- **AND** HTML-like owner names or field values SHALL remain literal text

### Requirement: Return uses the ordinary timed action interface

`Travel to Hearth Fire` SHALL use the Actions menu and ordinary progress and cooldown presentation. The server SHALL convert five interruptible seconds to ticks using configured TickRate before publishing the action registry. There SHALL be no stamina charge or Travel Weariness. A missing home SHALL give a clear rejection.

#### Scenario: Admit return before retiring interactions
- **WHEN** return is accepted
- **THEN** prior movement SHALL stop and build, craft and link interactions SHALL use ordinary cleanup before progress begins
- **AND** rejected admission SHALL NOT perform that cleanup

#### Scenario: Ordinary successful channel
- **WHEN** an eligible character activates return and waits without interruption
- **THEN** the character SHALL travel after five seconds without a stamina charge

#### Scenario: No active hearth
- **WHEN** a character without an active home requests return
- **THEN** the server SHALL reject it and SHALL NOT create a hearth or choose an alternative travel destination

#### Scenario: Prior build or craft is still pending
- **WHEN** an eligible character starts return with an earlier build preview or personal craft
- **THEN** ordinary cancellation SHALL remove that preview, phantom and craft before return progress
- **AND** later return cancellation or failure SHALL NOT revive that earlier work

### Requirement: Return respects combat swimming and knockout

Return SHALL be forbidden during combat, swimming, and active knockout. It SHALL be allowed while standing in shallow water and while lying after authoritative knockout resolution. Eligibility SHALL be revalidated throughout progress and immediately before transfer; in particular combat SHALL be checked again before relocation.

#### Scenario: Combat starts during progress
- **WHEN** the character enters combat before relocation
- **THEN** return SHALL be canceled and the character SHALL not travel

#### Scenario: Swimming and shallow standing
- **WHEN** a swimming character requests return
- **THEN** it SHALL be rejected
- **AND** a character standing in shallow water SHALL remain eligible under this restriction

#### Scenario: Post-knockout lying
- **WHEN** knockout has ended and the character is still lying
- **THEN** return SHALL be eligible without standing first, subject to its other restrictions

### Requirement: Return requires uninterrupted gameplay inactivity

Progress SHALL cancel immediately on a movement command, any attempt to launch another gameplay action even if rejected, any received damage, combat, swimming, or disconnect. Commands need not cause displacement to interrupt. Chat and personal-window opening SHALL NOT interrupt. Invalid or stale network input SHALL NOT bypass ordinary session and input-validity guards.

#### Scenario: Movement cannot displace the player
- **WHEN** a current valid WASD or ground-movement command occurs during progress but collision or lying prevents movement
- **THEN** return SHALL still cancel before movement eligibility is decided

#### Scenario: Rejected other-action attempt
- **WHEN** another gameplay-action attempt occurs during progress and fails its requirements or cooldown check
- **THEN** return SHALL already be canceled and SHALL NOT resume after the rejection

#### Scenario: Damage without combat
- **WHEN** the character receives damage without entering combat
- **THEN** return SHALL cancel

#### Scenario: Chat and personal windows
- **WHEN** the player chats or opens a personal window without attempting gameplay work
- **THEN** return progress SHALL continue

#### Scenario: Connection closes during progress
- **WHEN** the connection closes before authorized transfer begins
- **THEN** progress SHALL cancel through ordinary action cleanup and the character SHALL remain at the source without starting return cooldown

### Requirement: Return resolves the current exact home

Return SHALL use known runtime metadata and resolve the active hearth immediately before relocation, not freeze the home when progress begins. `Unknown` metadata SHALL fail closed without starting an asynchronous lookup. Changing the active home SHALL NOT alone cancel progress. The destination SHALL be the exact hearth position, checked for the player footprint only. A blocked destination SHALL fail clearly without searching nearby or using random spawn.

#### Scenario: Home changes during progress
- **WHEN** the active hearth changes while return progresses
- **THEN** the completed return SHALL target the new active hearth

#### Scenario: Home changes while transfer is queued
- **WHEN** the active hearth changes after transfer admission but before destination relocation
- **THEN** the target world SHALL resolve the new active home before spawning the character
- **AND** queued coordinates SHALL NOT relocate the character to the retired home

#### Scenario: Home changes while its AOI is being prepared
- **WHEN** the full home identity or position changes during target preparation
- **THEN** the unpublished old AOI registration SHALL be retired and the current target prepared within the same timeout
- **AND** final resolution, live-home validation and exact spawning SHALL share the surface lock, with actual coordinates passed to participants and position persistence

#### Scenario: Destination is blocked
- **WHEN** the exact hearth destination cannot fit the player because of an obstacle
- **THEN** return SHALL fail with a clear message, no relocation, and no cooldown

#### Scenario: Carried footprint is larger
- **WHEN** a carrying player fits at the destination but the carried object's footprint would not
- **THEN** destination occupancy SHALL evaluate only the player footprint and SHALL NOT reject merely because of the carried object

### Requirement: Return transfers layers and carried objects

Return SHALL allow a cave or other underground origin, including transfer to the surface home on another layer. A carried world object SHALL travel with the character through the existing transfer and rollback rules. Failure SHALL preserve the source body and valid carry state rather than duplicate or discard them.

#### Scenario: Underground return carrying a chest
- **WHEN** an eligible underground character successfully returns while carrying a chest
- **THEN** the character and chest SHALL arrive together at the surface hearth

#### Scenario: Transfer fails
- **WHEN** destination spawning fails after transfer preparation
- **THEN** ordinary rollback SHALL restore the source body and carry state without granting return success

#### Scenario: Roll back with a full source world
- **WHEN** other spawns use the remaining free capacity while transfer prepares a blocked target
- **THEN** the source SHALL retain enough slots for the player, carried object and both inventory trees
- **AND** restoration SHALL preserve the original fractional position, heading and posture without rereading inventories or rechecking destination eligibility at the source

#### Scenario: Late target rejection
- **WHEN** target setup fails after the player inventories have been loaded and indexed
- **THEN** cleanup SHALL remove only the failed attempt's containers and index entries, including nested ones
- **AND** the original inventory and carry state SHALL remain available on rollback

#### Scenario: Publish the transfer outcome
- **WHEN** transfer or rollback attaches the player to a new world entry
- **THEN** the client SHALL receive the restored carry state or the ordinary recovery warning after that entry
- **AND** each inbound command SHALL use one layer snapshot for routing

### Requirement: Return cooldown commits only on successful relocation

Return SHALL use the existing independent persisted action cooldown of six minutes. It SHALL start only when the authoritative destination body successfully spawns, not at request admission, progress completion, or socket acknowledgement. Cancellation, rejection, timeout, and rolled-back transfer SHALL NOT start it. Offline time SHALL count under existing cooldown rules.

#### Scenario: Accepted transfer later fails
- **WHEN** a transfer request is accepted but the destination spawn fails
- **THEN** return cooldown SHALL NOT start

#### Scenario: Accepted transfer fails before source capture
- **WHEN** transfer character loading, source saving or source validation fails before detach
- **THEN** the exact original deferred action SHALL finish without cooldown or destructive carry capture
- **AND** a late result SHALL NOT cancel a replacement body, session or action generation

#### Scenario: Successful transfer and later reconnect
- **WHEN** return succeeds and the player reconnects while the six-minute deadline is unexpired
- **THEN** the ordinary action state SHALL preserve that deadline and remaining cooldown presentation

#### Scenario: Participant recovery after body relocation
- **WHEN** the target body has successfully relocated and a carry participant uses its ordinary restoration-failure recovery
- **THEN** the authoritative body relocation SHALL still count as return success and start the cooldown exactly once
- **AND** the participant SHALL retain its existing warning and recovery behavior

### Requirement: Post-knockout access uses the same return action

After active knockout ends, the knockout window SHALL show `Travel to Hearth Fire` beside `Stand Up`. It SHALL invoke the same progress, restrictions, and cooldown as the menu action. Successful return from lying SHALL stand the character; failed return or rollback SHALL preserve the original lying state.

#### Scenario: Button becomes available after knockout
- **WHEN** active knockout resolves and the character remains lying
- **THEN** the window SHALL expose the ordinary return action beside `Stand Up`, without automatic or instant travel

#### Scenario: Successful return stands the character
- **WHEN** a lying post-knockout character successfully returns
- **THEN** the destination character SHALL stand

#### Scenario: Failed return leaves the character lying
- **WHEN** return from post-knockout lying fails or rolls back
- **THEN** the source character SHALL remain lying

### Requirement: Login fallback differs from voluntary return

Login SHALL first reattach a live detached body, then try the saved position, exact current Hearth if available, nearby saved-position candidates and existing random spawn in order. Missing ownership SHALL skip the Hearth without creating one or causing failure. Each candidate SHALL retain its layer and the character's runtime KO and combat state. Voluntary return SHALL NOT search nearby.

#### Scenario: Finalize a login candidate
- **WHEN** a login candidate succeeds
- **THEN** the owning shard lock SHALL cover body creation, character registration and attachment or logout
- **AND** successful attachment SHALL retire offline runtime caches under that lock before a later disconnect or expiry can publish a newer snapshot

#### Scenario: Recover on another layer
- **WHEN** a cross-layer candidate succeeds
- **THEN** the server SHALL preserve lying pose and update the client layer
- **AND** after finalization outside the lock it SHALL synchronously reuse `UpdateCharacterPositionAndLayer` with an independent bounded context, without a new query, schema, atomic checkpoint or subsequent attachment or logout based on the spawned handle
- **AND** failure of this ordinary write SHALL retain the authoritative body and existing transfer warning policy

#### Scenario: Permanent death during cross-layer login position write
- **WHEN** the login position write is delayed and a world update kills the newly spawned player
- **THEN** the client SHALL already be attached and receive the ordinary DeathDialog and observer mode
- **AND** completing or timing out the position write SHALL NOT attach the corpse, queue a new logout or send ordinary EnterWorld after death

#### Scenario: Saved position is blocked and no home exists
- **WHEN** normal login cannot use the saved position and the character has no active hearth
- **THEN** normal login SHALL try nearby positions around the saved position and then existing random spawn if necessary
- **AND** no hearth SHALL be created

#### Scenario: Saved position is blocked but home is free
- **WHEN** normal login cannot use the saved position and the active hearth position is free
- **THEN** the character SHALL spawn at that hearth, including on its surface layer

#### Scenario: Saved position and home are blocked
- **WHEN** both exact positions are blocked
- **THEN** normal login SHALL first try near the saved player position, not near the hearth, and then existing random spawn if necessary

#### Scenario: Detached body still exists
- **WHEN** a reconnect can reattach the existing live body
- **THEN** it SHALL reattach in place without applying home fallback or creating another hearth

#### Scenario: Cross-layer fallback has a stale saved layer
- **WHEN** a detached surface body exists after fallback but the login snapshot still names the old layer
- **THEN** that authoritative body SHALL be reattached before any new spawn, using its actual position and layer

#### Scenario: Ordinary final save follows cross-layer fallback
- **WHEN** a successful surface fallback is followed by ordinary character save, expiry or restart
- **THEN** the existing position/layer write SHALL allow reloading the surface layer despite ordinary CharacterSaver omitting Layer
- **AND** accepted independent-checkpoint loss and ordinary write-failure semantics SHALL remain unchanged

#### Scenario: Disconnect follows successful attachment
- **WHEN** a later disconnect and expiry capture a fresh runtime snapshot after attachment
- **THEN** old-layer cache retirement SHALL already have completed under the attached body's lock
- **AND** no delayed attachment cleanup SHALL delete that newer health/combat snapshot

### Requirement: Runtime transitions precede persistence

Construction SHALL change objects and ownership together on the surface before serialization and SQL and report success only after commit. Known runtime state including absence and terminal state SHALL prevail. All Hearth reads and saves, including death and REST cleanup, SHALL run synchronously under the surface lock with five seconds per read or transaction.

#### Scenario: Finish on the owning shard
- **WHEN** terminal work originates on another layer
- **THEN** cleanup SHALL finish after source unlock and before the current call returns without nesting shard locks
- **AND** Hearth SHALL NOT add a save queue, SQL retry, asynchronous acknowledgment, durable operation journal or runtime rollback

#### Scenario: Database is slow after construction
- **WHEN** a character completes a Hearth while its save is delayed
- **THEN** the completed object SHALL already be that character's only active runtime home
- **AND** the site SHALL NOT remain available for another construction completion
- **AND** the owning call SHALL wait for commit before reporting success, accepting whole-game-loop delay

#### Scenario: Saved ownership is older than runtime
- **WHEN** a read reflects an earlier home after replacement or revocation in runtime
- **THEN** the known runtime state SHALL remain unchanged and the saved result SHALL NOT restore ownership or the old green Hearth

#### Scenario: Terminal notification arrives during SQL
- **WHEN** a different layer marks the character terminal while the surface owner is waiting on SQL
- **THEN** PendingTerminal SHALL block new acquisition and return without changing the association from that notifying path
- **AND** the surface owner SHALL apply terminal cleanup to the latest association before allowing later acquisition

#### Scenario: Old source handle is reused
- **WHEN** owning work observes that a prepared source object was removed and its handle was reused
- **THEN** it SHALL NOT mutate the replacement entity or assign it Hearth ownership

### Requirement: Construction saves its final objects and association synchronously

After processing the final branch, transforming objects and updating the runtime index, construction SHALL serialize and save the new Hearth, any previous unlit campfire, `character_hearth` and the durable object-ID watermark in one existing `WithTx` call with a five-second context. It SHALL retain dirty flags and any previous raw chunk pin until saving returns.

#### Scenario: Preserve ordinary persistence responsibilities
- **WHEN** construction saves its final state
- **THEN** object and chunk dirty flags SHALL remain set and character, inventory, material, stamina and corpse persistence SHALL remain independent
- **AND** serialization, SQL, commit or association row-count failure SHALL stop the server without rollback of runtime state, SQL retry or a construction save queue

#### Scenario: First construction commits
- **WHEN** a character completes their first Hearth
- **THEN** the new object, association and durable ID watermark SHALL be saved in one transaction before success is returned
- **AND** ownership SHALL require no asynchronous save acknowledgment

#### Scenario: Replacement includes an inactive previous home
- **WHEN** construction replaces a previous home held in the raw chunk cache
- **THEN** the same transaction SHALL save that object's campfire state together with the new Hearth and association
- **AND** its chunk pin SHALL remain held until saving returns, while ordinary object/chunk dirty flags remain intact

#### Scenario: Association write does not affect exactly one row
- **WHEN** `SetCharacterHearth` returns an affected-row count other than one during construction saving
- **THEN** the entire server SHALL stop without reporting construction success, retrying SQL or rolling runtime back

### Requirement: Database errors stop the entire server

Any Hearth database read, write or commit error, unknown commit outcome or invalid query result SHALL stop the entire server without retry or recovery. Expected absent rows and unknown metadata awaiting synchronous preparation SHALL NOT count as failures. Only the preceding account-scoped REST DELETE SHALL return HTTP 500 on SQL error. Subsequent Hearth cleanup SHALL retain the fatal policy.

#### Scenario: A database operation fails
- **WHEN** a Hearth database read, write or commit returns an actual error
- **THEN** the entire server SHALL stop instead of continuing gameplay or retrying SQL
- **AND** the error SHALL NOT be interpreted as absence of a home

#### Scenario: A home query finds no association
- **WHEN** a home lookup reports expected absence through `sql.ErrNoRows`
- **THEN** Unknown ownership SHALL resolve any saved association through the lazy repair requirement before establishing `NoHome`
- **AND** confirmed absence SHALL remain an ordinary result

### Requirement: Home metadata preserves known runtime state

The surface shard SHALL serialize home reads and association changes. `LoadIfUnknown` SHALL install copied data only for Unknown, preserving NoHome, CurrentHome and terminal states. The index SHALL retain records for the process lifetime without loading, version, dirty acknowledgment or eviction protocols.

#### Scenario: Notify terminal ownership from another layer
- **WHEN** the index records PendingTerminal or Terminal
- **THEN** it SHALL hold only a short mutex, never across SQL, shard locks or ECS callbacks
- **AND** return and collision SHALL use eligible ownership while the copied activation reverse snapshot SHALL also include PendingTerminal associations

#### Scenario: A known character is loaded again
- **WHEN** login or construction already has known metadata
- **THEN** its home lookup SHALL skip SQL and preserve the current state

#### Scenario: An old association is offered for a known absent home
- **WHEN** loaded metadata names a home for a character already known to have NoHome
- **THEN** LoadIfUnknown SHALL preserve NoHome

#### Scenario: Pending terminal owner is inspected for activation
- **WHEN** an object belongs to a character whose terminal notification is pending
- **THEN** the reverse snapshot SHALL retain its association so activation does not mistake it for an orphan
- **AND** ordinary Owner lookup SHALL NOT grant that character return or passage eligibility

### Requirement: Hearth ownership is prepared before raw activation

After gate and state checks and before spawning raw entities, ChunkManager SHALL pass the current activation window to one optional generic preparer. The surface SHALL exclude deleted rows and already-live IDs and consult copied reverse snapshots. Unresolved Hearth keys SHALL use one `GetCharacterHearthOwners` batch under the surface lock with a five-second context. Empty and fully known sets SHALL need no SQL.

#### Scenario: Limit preparation to this activation pass
- **WHEN** a raw backlog exceeds available entity capacity or existing drop and hole budgets
- **THEN** preparation SHALL cover only the reachable window and SHALL NOT scan the deferred tail
- **AND** activation SHALL read the prepared rows again and skip deleted rows and IDs already represented by live entities

#### Scenario: Hydrate eligible offline owners
- **WHEN** ownership preparation returns saved owners
- **THEN** `LoadIfUnknown` SHALL also hydrate eligible offline owners while preserving known runtime state
- **AND** existing chunk generations, gates, dirty behavior and load workers SHALL remain unchanged
- **AND** dead-observer AOI removal capable of activating chunks SHALL hold its existing shard lock

#### Scenario: A chunk contains no unresolved Hearth
- **WHEN** the current activation candidates contain no Hearth needing owner metadata
- **THEN** activation SHALL issue no Hearth owner query

#### Scenario: Several offline owners have Hearths in one chunk
- **WHEN** a chunk contains several unresolved Hearths with eligible offline owners
- **THEN** one batch query SHALL hydrate all those owners before entity creation or visibility

#### Scenario: Raw cache duplicates a live entity
- **WHEN** a current raw row has the same object ID as an already live entity, or the row is deleted
- **THEN** Hearth preparation SHALL skip that row without changing its live entity or writing a campfire conversion

#### Scenario: Owner state changes while the batch is read
- **WHEN** a PendingTerminal notification arrives during the synchronous batch read
- **THEN** activation SHALL honor current terminal metadata and SHALL NOT normalize that pending owner's Hearth as an orphan

### Requirement: Orphan normalization commits before activation

The construction raw conversion helper SHALL turn true orphans into ordinary unlit campfire copies, preserving composite identity and position, applying campfire definition and HP, clearing old behavior data and setting current lastTick. All copies in this activation pass SHALL use one synchronous five-second transaction with existing `UpsertObject` before `UpsertRawObject` or entity creation.

#### Scenario: Publish only committed normalization
- **WHEN** preparing orphan objects
- **THEN** SQL, commit or invalid-result failure SHALL stop the server without exposing partial normalization
- **AND** normalization SHALL NOT require new SQL, schema, per-object queries, workers, generation protocols or deferred restoration

#### Scenario: Several Hearths have no valid owner
- **WHEN** a batch confirms several true orphan Hearth candidates
- **THEN** one transaction SHALL save all campfire copies before any raw-cache replacement or ECS activation
- **AND** each converted object SHALL retain its identity and position with campfire HP, cleared data and current lastTick

#### Scenario: Orphan saving fails
- **WHEN** the orphan transaction returns an SQL or commit error
- **THEN** the entire server SHALL stop and the activation callback SHALL NOT apply the orphan copies or expose their entities

#### Scenario: Owner died before restart
- **WHEN** a restored Hearth has no valid alive owner after restart
- **THEN** it SHALL be saved and exposed as an ordinary unlit campfire without inferring an owner or replaying construction

### Requirement: Final-cycle preparation precedes costs

Before consuming the final branch or stamina, construction SHALL validate and prepare immediate completion. Under the surface lock it SHALL use direct `GetCharacterHearth` for unknown ownership and `WaitPreloaded` for an unloaded previous home, each with an independent five-second context. Success SHALL hydrate the index and finish in the same call without an extra cycle, retry result or preparation queue.

#### Scenario: Wait for the old chunk
- **WHEN** preparation needs the previous home
- **THEN** a blocking pin SHALL retain the chunk through its existing I/O gate and pin counter, releasing the mutex before waiting for the loader
- **AND** serial waits MAY delay every layer at the shard barrier while movement and cancellation commands remain queued

#### Scenario: Preserve the final cycle during preparation
- **WHEN** preparation waits or is rejected
- **THEN** materials, stamina, processed progress and ownership SHALL remain unchanged
- **AND** expected shutdown unavailability SHALL refuse completion before costs while genuine database or I/O errors SHALL remain fatal
- **AND** successful payment SHALL NOT leave a completed site waiting for a database response

#### Scenario: Unknown ownership is resolved during the final cycle
- **WHEN** the final cycle reads unknown ownership successfully and the old-home source is ready or no home exists
- **THEN** the index SHALL be hydrated and construction SHALL complete in the same call without another action cycle

#### Scenario: Previous home chunk is not ready
- **WHEN** the last branch is reached before the required previous-home chunk is ready
- **THEN** the owning call SHALL retain the chunk and await its existing loader without consuming the branch or stamina
- **AND** successful loading SHALL allow completion in the same call without another action cycle or player click
- **AND** the I/O mutex SHALL NOT remain held while the loader needs it

#### Scenario: Preparation becomes stale
- **WHEN** the prepared source or active ownership no longer matches immediately before final processing
- **THEN** the final cycle SHALL be revalidated or rejected without applying costs or an outdated ownership change

### Requirement: Unknown-home lookup repairs only its observed invalid association

For Unknown ownership, `LoadHome` SHALL follow `sql.ErrNoRows` from `GetCharacterHearth` with `GetSavedCharacterHearth` before publishing NoHome. It SHALL validate any saved character and composite object key, then synchronously use the existing persistence component's `DeleteInvalidCharacterHearth` only for that exact association while still invalid.

#### Scenario: Bound a conditional repair
- **WHEN** the surface owner resolves an invalid saved link
- **THEN** each read and the repair transaction SHALL have an independent five-second context under the surface lock
- **AND** zero or one affected row SHALL be accepted while malformed identity, other row counts, read, write and commit failures SHALL be fatal
- **AND** repair SHALL NOT add object or chunk loading, upsert, retry, SQL, schema or core hooks

#### Scenario: Unknown owner has an invalid saved link
- **WHEN** the filtered home lookup finds no valid home but the saved lookup finds an association
- **THEN** conditional repair SHALL finish before LoadIfUnknown publishes NoHome
- **AND** a changed association or a now-valid source SHALL survive the conditional delete

#### Scenario: No saved association exists
- **WHEN** both lookups report expected absence
- **THEN** NoHome SHALL be installed without a write
- **AND** a valid first lookup SHALL still require only one read and known state SHALL require no SQL

#### Scenario: A converted orphan retains an old SQL link
- **WHEN** orphan normalization leaves a saved association pointing to the resulting campfire
- **THEN** filtered restoration SHALL continue to yield no active home after restart
- **AND** lazy repair SHALL NOT promise a global cleanup, scan unvisited data or reread known NoHome/Terminal

### Requirement: Recovery accepts independent checkpoints

Crash recovery SHALL use independent character, object and ownership snapshots. Recent progress or a Hearth operation interrupted before commit MAY roll back. Invalid links SHALL grant no home, and a saved Hearth without valid ownership SHALL become an unlit campfire before visibility. Recovery SHALL NOT infer ownership, upgrade a campfire, replay an unsaved final cycle or change ordinary material or stamina durability.

#### Scenario: Process fails before construction commit
- **WHEN** the process fails after runtime completion but before its construction transaction commits
- **THEN** recovery MAY restore earlier saved progress or ownership instead of the unsaved completion
- **AND** it SHALL NOT fabricate the lost finisher or replay the final cycle

#### Scenario: Process fails before terminal commit
- **WHEN** death or home revocation exists only in memory because the process fails before synchronous terminal cleanup commits
- **THEN** recovery MAY use the earlier saved character and home state
- **AND** the feature SHALL NOT claim every runtime terminal change survived the restart

#### Scenario: Association points to invalid saved data
- **WHEN** saved ownership points to a missing object, an ordinary campfire, another unsupported type, or a deleted character
- **THEN** the association SHALL NOT provide a home or return destination
- **AND** recovery SHALL NOT recreate the object, upgrade its type, or infer a replacement owner

#### Scenario: Saved Hearth has no valid association
- **WHEN** a saved Hearth has no valid owning association after a partial save or crash
- **THEN** it SHALL be converted to an ordinary unlit campfire before becoming visible
- **AND** it SHALL NOT acquire an owner from nearby players, a build initiator, or a later retry caller

#### Scenario: Ordinary shutdown cannot finish saving
- **WHEN** ordinary shutdown or process failure interrupts a pending owning operation before its Hearth transaction commits
- **THEN** the unsaved portion MAY be lost under the same recovery rules
- **AND** shutdown SHALL preserve ordinary final-save ordering without a Hearth dirty flush or new operation drain and SHALL NOT claim a fully atomic world checkpoint

### Requirement: Synchronous cost and retained metadata are explicit

Five seconds SHALL bound each Hearth read or transaction. Prior waits for the persistence mutex and serial operations MAY block every layer longer. Activation SHALL limit work to the current raw window and returned owners with at most one owner batch and one orphan transaction per pass, without a separate numeric Hearth cap. Memory SHALL grow with the characters encountered over the process lifetime.

#### Scenario: Evaluate runtime cost
- **WHEN** measuring synchronous delays and metadata retention
- **THEN** cost reporting SHALL NOT introduce a save queue, production metrics, per-player labels or world scans

#### Scenario: Several synchronous operations run in one owning call
- **WHEN** preparation waits for a persistence gate and then reads, loads or saves
- **THEN** the overall delay MAY exceed five seconds despite the separate operation deadlines

#### Scenario: More characters have visited than are currently online
- **WHEN** previously encountered characters leave the world
- **THEN** their metadata SHALL remain in the index and memory reporting SHALL account for those retained entries

### Requirement: Deployment starts from the approved clean database

This feature SHALL provide its schema changes without legacy-character backfill, inheritance migration, or automatic world cleanup. The project owner's planned clean-database preparation SHALL be a deployment prerequisite, not a gameplay or application-side compatibility mechanism.

#### Scenario: Feature is deployed
- **WHEN** the feature is prepared for release
- **THEN** schema and generated persistence contracts SHALL be deployed coherently and the application SHALL NOT run a legacy-player backfill or clear the database itself
