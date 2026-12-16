[![Go](https://github.com/arksu/origin_go/actions/workflows/go.yml/badge.svg)](https://github.com/arksu/origin_go/actions/workflows/go.yml)

# Origin Go

Backend and tooling for a 2D MMO/survival prototype.

This repository contains the server, data definitions, tools, and web clients used to build and experiment with the game. Contributions are welcome, including bug fixes, gameplay improvements, tooling, docs, and tests.

## Welcome

If you want to explore or contribute, a good place to start is:

- `docs/` for design notes, ADRs, and feature specs
- `cmd/gameserver` for server entrypoint
- `internal/` for game/runtime/server systems
- `data/` for item/object/crafting definitions
- `web_new/` for the main web client

Project components:

- Go game server (`cmd/gameserver`)
- map generator (`cmd/mapgen`)
- load-test runner (`cmd/load_test`)
- modern web client (`web_new`)
- terrain editor (`web_editor_terrain`)

## Tech Stack

- **Backend:** Go 1.25.5, PostgreSQL 18.1+, Redis, Protobuf, sqlc
- **Architecture:** ECS + shard-based world simulation + event bus
- **Frontend:** Vue 3 + TypeScript + PixiJS (in `web_new` and `web_editor_terrain`)

## Repository Layout

```text
.
├── cmd/                    # binaries: gameserver, mapgen, load_test
├── internal/               # game/runtime/server packages
├── data/                   # item/object definitions (JSON/JSONC)
├── migrations/             # DB schema
├── api/proto/              # protobuf contracts
├── docs/                   # spec/ADR/PRD/features
├── web_new/                # main web client
└── web_editor_terrain/     # terrain editor tool
```

## Prerequisites

- Go **1.25.5**
- `protoc` (CI uses `23.x`)
- `protoc-gen-go`
- `sqlc`
- **PostgreSQL 18.1 or later** is required for the server, database tools, and
  integration tests. Docker Compose provides PostgreSQL 18.1.
- Redis (or `docker compose` service)

Install codegen tools:

```bash
go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
go install github.com/sqlc-dev/sqlc/cmd/sqlc@latest
```

## Quick Start (Backend)

This is the fastest way to get the backend running locally.

1. Start infrastructure:

```bash
docker compose up -d
```

2. Once PostgreSQL is ready, run the game server from the repository root.
   The defaults match Docker Compose (`origin` on `localhost:5430`).

```bash
make run
```

### Database migrations

The database must already exist on **PostgreSQL 18.1 or later**.
`gameserver` creates the configured schema (`DATABASE_SCHEMA`, default `origin`)
and applies pending embedded up migrations before opening the game connection
pool. The role needs permission to create the schema if missing and to run
the pending DDL. Each schema tracks its own
version and dirty flag in `schema_migrations`. Restarts with no pending SQL
leave that record unchanged.

Stop the previous server after its final save before upgrading. The first
tracked startup also supports databases initialized with the existing
`schema.sql` and the earlier manual migrations. No manual version assignment
is needed. A migration failure stops startup. If the version is dirty, check
the failed SQL and repair the database and version together before restarting.
The server never forces a version or runs down migrations.

For a schema change, add the next numbered `migrations/NNNNNN_name.up.sql`
using unqualified table names. Keep released migrations immutable. Update
`migrations/schema.sql` for sqlc and test fixtures, run `make sqlc`, and rebuild
the server. To test against a disposable PostgreSQL 18.1+ database, run

```bash
ORIGIN_MIGRATE_TEST_DSN='postgres://user:password@localhost/testdb' go test ./internal/migrate
```

## Quick Start (Web Client)

Run the main web client in a separate terminal:

```bash
cd web_new
npm install
npm run dev
```

## Build Workflows

### Blender game assets

Editable 3D sources live here:

- `art_source/character/male_commoner/source.blend`
- `art_source/equipment/stone_axe/source.blend`

Open a source in Blender, make and save the edit, then run the asset CLI from the
repository root. Builds are deterministic and headless: they do not require the
Blender MCP or an open Blender window.

```bash
# Rebuild one model, its clips and textures.
tools/assets build character/male_commoner

# Rebuild only all animation clips, or one selected clip.
tools/assets build character/male_commoner --animations
tools/assets build character/male_commoner --animations --clip walk

# Rebuild every registered 3D asset, then inspect or reproduce it.
tools/assets build all
tools/assets validate all
tools/assets verify-reproducible all
```

The output catalog is atomically published to
`web_new/public/assets/game/asset-catalog.json`. Animation-only builds keep the
existing model and texture artifacts only when the saved rest rig, mesh, sockets,
grips and toolchain remain compatible; otherwise run a full asset build.

The locked local toolchain is Node 25.8.0, Blender 5.2.1 LTS build
`9e2066aef7ef`, and KTX-Software 4.4.2. For setup, browser review, asset budgets
and failure recovery, see [the full Blender asset workflow](docs/assets/README.md).

Run `tools/assets setup` once after checkout to download and verify the locked
KTX encoder into the project-local tool cache. Builds themselves remain offline.

### 2D tile atlas (TexturePacker)

Editable sprite sources live in `art_source/tiles/` — one PNG per sprite, the
relative path is the atlas frame key (`bog/b1.png`, `terrain/heath/…`). Rebuild
the game atlas (`web_new/public/assets/game/tiles.json` + `tiles.png`) after
editing sprites:

```bash
python3 tools/pack_texturepacker_atlas.py \
    art_source/tiles \
    web_new/public/assets/game/tiles.json \
    web_new/public/assets/game/tiles.png
```

To split an atlas back into individual sprites (defaults reproduce
`art_source/tiles`):

```bash
python3 tools/extract_texturepacker_atlas.py
```

Both tools are pure Python stdlib, deterministic, and self-verifying (every
frame is pixel-checked against the atlas). The output is compatible with the
PixiJS v8 Spritesheet loader, including `rotated` (90° CW) and `trimmed`
frames; `aliases` are never emitted. Flags, engine conventions and tests are
documented in [`tools/README.md`](tools/README.md).

### Local build workflow (Makefile)

Core targets:

```bash
make proto            # generate Go protobuf code
make sqlc             # generate repository code from SQL
make build            # build gameserver (depends on proto + sqlc)
make run              # run gameserver (depends on proto + sqlc)
make test             # run all Go tests (depends on proto + sqlc)
make map-gen          # run map generator
make map-gen-build    # build map generator
make load-test        # run load test
make load-test-build  # build load test binary
```

### CI build workflow (GitHub Actions)

Workflow: `.github/workflows/go.yml`

On push/PR to `main`, CI will:

1. setup Go 1.25.5
2. install `protoc` (23.x)
3. install `protoc-gen-go` and `sqlc`
4. run `sqlc generate`
5. verify generated files are committed
6. generate protobuf code
7. build `gameserver`

## Useful Commands

### Map generation

```bash
go run ./cmd/mapgen -gen-config etc/mapgen/presets/default.yaml
```

Mapgen is now **preset-driven**. Generation shaping options (rivers, biomes, climate, ecology) live in YAML presets under `etc/mapgen/presets/`.

Core mapgen flags:

- `-gen-config` (default `etc/mapgen/presets/default.yaml`)
- `-chunks-x` (optional runtime override)
- `-chunks-y` (optional runtime override)
- `-seed` (optional runtime override, `0` = current time)
- `-threads` (optional runtime override)
- `-png-export`
- `-png-overview-only` (implies `-png-export=true`; writes only `overview.png`; skips DB writes and DB connection)
- `-png-dir`
- `-png-scale`
- `-png-highlight-rivers`

Preset examples:

- `etc/mapgen/presets/default.yaml` - balanced default
- `etc/mapgen/presets/hnh.yaml` - Haven & Hearth inspired biome flavor
- `etc/mapgen/presets/minecraft_like.yaml` - Minecraft-style climate/region profile

Lake size/shape knobs are configured in YAML under `river`:

- `lake_size_small_min`, `lake_size_small_max`
- `lake_size_medium_min`, `lake_size_medium_max`
- `lake_size_large_min`, `lake_size_large_max`
- `lake_size_medium_chance`, `lake_size_large_chance`

Example with PNG export:

```bash
go run ./cmd/mapgen \
  -gen-config etc/mapgen/presets/hnh.yaml \
  -png-export \
  -png-dir map_png \
  -png-scale 1
```

Example overview-only export (no DB access):

```bash
go run ./cmd/mapgen \
  -gen-config etc/mapgen/presets/minecraft_like.yaml \
  -png-overview-only \
  -png-dir map_png
```

### Load testing

```bash
make load-test-build
./load_test --clients=20 --duration=60s
```

Detailed scenarios and flags: `cmd/load_test/README.md`.

## Web Projects

### `web_new` (main client)

```bash
cd web_new
npm install
npm run dev
```

Other scripts:

- `npm run build`
- `npm run type-check`
- `npm run lint`
- `npm run proto`

### `web_editor_terrain` (terrain editor)

```bash
cd web_editor_terrain
npm install
npm run dev
```

## Configuration

- Server loads config from `config.yaml` (if present) and environment variables.
- Defaults are defined in `internal/config/config.go`.
- Environment keys follow dot-to-underscore convention (example: `game.tick_rate` -> `GAME_TICK_RATE`).

Health configuration example (`config.yaml`):

```yaml
game:
  # MHP multiplier: default 1.0, allowed range 0.8-1.2.
  # Fixed for the lifetime of a world. Change only after a full world wipe;
  # changing it live or across restarts can permanently clamp existing HHP.
  life_death_factor: 1.0
```

The same restriction applies to the `GAME_LIFE_DEATH_FACTOR` environment override.

## Contributing

Contributions of all sizes are useful. If you are not sure where to start, docs updates, small bug fixes, tests, and cleanup PRs are all welcome.

### Before opening a PR

1. Open an issue first for large changes (new systems, protocol changes, major refactors) so the approach can be aligned early.
2. Keep PRs focused on one change when possible.
3. Include a short description of the behavior change and how you tested it.

### Recommended local checks

```bash
make test
```

For frontend changes in `web_new`:

```bash
cd web_new
npm run type-check
npm run lint
```

### Reporting bugs

Please include:

- what you expected to happen
- what actually happened
- reproduction steps
- logs/error messages (if available)
- screenshots/video for UI issues (if relevant)

## Community Guidelines

- Be respectful and constructive in issues and PR reviews.
- Assume good intent and focus feedback on the code and behavior.
- Prefer clear problem statements and reproducible reports.

## Documentation

- Product/game spec: `docs/spec.md`
- Feature docs: `docs/features/`
- ADRs: `docs/adr/`
- PRDs/checklists: `docs/prd/`

## License

MIT (`LICENSE`)
