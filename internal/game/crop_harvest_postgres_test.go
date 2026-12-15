package game

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	constt "origin/internal/const"
	"origin/internal/ecs"
	"origin/internal/ecs/components"
	"origin/internal/game/inventory"
	gameworld "origin/internal/game/world"
	netproto "origin/internal/network/proto"
	"origin/internal/persistence/repository"
	"origin/internal/persistence/testutil"
	"origin/internal/types"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestCropHarvestPostgresShutdownSavesMovedItemAndDirtyChunk(t *testing.T) {
	for _, toHand := range []bool{false, true} {
		t.Run(map[bool]string{false: "hand_to_grid", true: "grid_to_hand"}[toHand], func(t *testing.T) {
			db := testutil.NewPostgres(t, "ORIGIN_OBJECT_HEALTH_TEST_DSN", filepath.Join("..", "..", "migrations", "schema.sql"))
			f := newCropHarvestFixture(t)
			logger := zap.NewNop()
			ctx := t.Context()
			_, err := db.Queries().UpsertChunk(ctx, repository.UpsertChunkParams{
				Region: 1, TilesData: bytes.Repeat([]byte{types.TileGrass}, constt.ChunkSize*constt.ChunkSize),
			})
			require.NoError(t, err)
			cfg := spotLifecycleConfig()
			cfg.Game.LoadWorkers = 1
			shard := &Shard{world: f.w, cropHarvest: f.harvest, logger: logger}
			cm := gameworld.NewChunkManager(cfg, db, f.w, shard, 0, 1, gameworld.NewObjectFactory(nil), nil, nil, logger)
			shard.chunkManager = cm
			stopped := false
			t.Cleanup(func() {
				if !stopped {
					cm.Stop()
				}
			})
			require.NoError(t, cm.WaitPreloaded(ctx, types.ChunkCoord{}))
			cm.RegisterEntity(500, 50, 50, false)
			require.True(t, cm.SetTile(0, 0, types.TilePlowed))
			f.harvest.deps.chunks = cm
			f.harvest.deps.withWorldRead = shard.WithWorldRead

			hand := f.w.SpawnWithoutExternalID()
			ecs.AddComponent(f.w, hand, components.InventoryContainer{OwnerID: 500, Kind: constt.InventoryHand, Version: 1})
			ecs.GetResource[ecs.InventoryRefIndex](f.w).Add(constt.InventoryHand, 500, 0, hand)
			ecs.WithComponent(f.w, f.player, func(owner *components.InventoryOwner) {
				owner.Inventories = append(owner.Inventories, components.InventoryLink{OwnerID: 500, Kind: constt.InventoryHand, Handle: hand})
			})
			source, from, to := hand, constt.InventoryHand, constt.InventoryGrid
			if toHand {
				source, from, to = f.root, to, from
			}
			ecs.WithComponent(f.w, source, func(c *components.InventoryContainer) { c.Items = []components.InvItem{lootItem(77, 202, 1)} })
			checkpoint, err := inventory.NewInventorySaver(logger).SerializeInventoriesStrict(f.w, 500, f.player)
			require.NoError(t, err)
			for _, row := range checkpoint {
				_, err = db.Queries().UpsertInventory(ctx, repository.UpsertInventoryParams{
					OwnerID: 500, Kind: row.Kind, Version: row.Version, Data: row.Data,
				})
				require.NoError(t, err)
			}
			move := inventory.NewInventoryOperationService(logger, nil, nil).ExecuteMove(f.w, 500, f.player, 1, &netproto.InventoryMoveSpec{
				Src: &netproto.InventoryRef{OwnerId: 500, Kind: netproto.InventoryKind(from)},
				Dst: &netproto.InventoryRef{OwnerId: 500, Kind: netproto.InventoryKind(to)}, ItemId: 77,
			}, nil)
			require.True(t, move.Success, move.Message)

			// Simulate a transient failure, then restore PostgreSQL just before
			// shutdown. No character saver can repair an incomplete harvest here.
			f.persist.err = context.DeadlineExceeded
			func() {
				shard.mu.Lock()
				defer shard.mu.Unlock()
				f.admit(t)
			}()
			op := &f.harvest.operations[0]
			require.Eventually(t, func() bool {
				op.mu.Lock()
				defer op.mu.Unlock()
				return op.phase == cropHarvestReady
			}, 3*time.Second, time.Millisecond)
			shard.mu.Lock()
			f.harvest.Update()
			op.due = time.Now().Add(time.Minute)
			f.harvest.deps.persister = gameworld.NewDroppedItemPersisterDB(db, logger)
			shard.mu.Unlock()
			require.Equal(t, cropHarvestRetry, op.phase)
			err = shard.Stop()
			stopped = true
			require.NoError(t, err)
			require.False(t, shard.pendingCropHarvest())
			saved, err := db.Queries().GetChunk(ctx, repository.GetChunkParams{Region: 1})
			require.NoError(t, err)
			require.Equal(t, byte(types.TilePlowed), saved.TilesData[0])

			rows, err := db.Queries().GetInventoriesByOwner(ctx, 500)
			require.NoError(t, err)
			loader := inventory.NewInventoryLoader(logger)
			data, warnings := loader.ParseInventoriesFromDB(rows)
			require.Empty(t, warnings)
			restarted := ecs.NewWorldWithCapacity(8, nil, 0)
			loaded, err := loader.LoadPlayerInventories(restarted, 500, data)
			require.NoError(t, err)
			require.Empty(t, loaded.Warnings)
			var ids []types.EntityID
			for _, handle := range loaded.ContainerHandles {
				container, _ := ecs.GetComponent[components.InventoryContainer](restarted, handle)
				for _, item := range container.Items {
					ids = append(ids, item.ItemID)
					if item.ItemID == 77 {
						require.Equal(t, to, container.Kind)
					}
				}
			}
			require.ElementsMatch(t, []types.EntityID{77, 100000, 100001, 100002}, ids)
		})
	}
}
