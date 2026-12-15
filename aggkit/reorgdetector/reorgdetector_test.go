package reorgdetector

import (
	"context"
	big "math/big"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	cfgtypes "github.com/agglayer/aggkit/aggkit/config/types"
	"github.com/agglayer/aggkit/aggkit/db"
	"github.com/agglayer/aggkit/aggkit/etherman"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	aggkittypesmocks "github.com/agglayer/aggkit/aggkit/types/mocks"
	common "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient/simulated"
	"github.com/stretchr/testify/require"
)

func Test_ReorgDetector(t *testing.T) {
	const subID = "test"

	ctx := context.Background()

	// Simulated L1
	clientL1 := simulated.NewBackend(nil, simulated.WithBlockGasLimit(10000000))

	// Create test DB dir
	testDir := path.Join(t.TempDir(), "reorgdetectorTest_ReorgDetector.sqlite")
	reorgDetector, err := New(etherman.NewDefaultEthClient(clientL1.Client(), nil, nil),
		Config{
			DBPath:              testDir,
			CheckReorgsInterval: cfgtypes.NewDuration(time.Millisecond * 100),
			FinalizedBlock:      aggkittypes.FinalizedBlock,
		}, L1)
	require.NoError(t, err)

	err = reorgDetector.Start(ctx)
	require.NoError(t, err)

	reorgSub, err := reorgDetector.Subscribe(subID)
	require.NoError(t, err)

	// Block 1
	header1, err := clientL1.Client().HeaderByHash(ctx, clientL1.Commit())
	require.NoError(t, err)
	require.Equal(t, uint64(1), header1.Number.Uint64())
	err = reorgDetector.AddBlockToTrack(ctx, subID, header1.Number.Uint64(), header1.Hash()) // Adding block 1
	require.NoError(t, err)

	// Block 2
	header2, err := clientL1.Client().HeaderByHash(ctx, clientL1.Commit())
	require.NoError(t, err)
	require.Equal(t, uint64(2), header2.Number.Uint64())
	err = reorgDetector.AddBlockToTrack(ctx, subID, header2.Number.Uint64(), header2.Hash()) // Adding block 1
	require.NoError(t, err)

	// Block 3
	header3Reorged, err := clientL1.Client().HeaderByHash(ctx, clientL1.Commit())
	require.NoError(t, err)
	require.Equal(t, uint64(3), header3Reorged.Number.Uint64())
	err = reorgDetector.AddBlockToTrack(ctx, subID, header3Reorged.Number.Uint64(), header3Reorged.Hash()) // Adding block 3
	require.NoError(t, err)

	// Block 4
	header4Reorged, err := clientL1.Client().HeaderByHash(ctx, clientL1.Commit())
	require.Equal(t, uint64(4), header4Reorged.Number.Uint64())
	require.NoError(t, err)
	err = reorgDetector.AddBlockToTrack(ctx, subID, header4Reorged.Number.Uint64(), header4Reorged.Hash()) // Adding block 4
	require.NoError(t, err)

	err = clientL1.Fork(header2.Hash()) // Reorg on block 2 (block 2 is still valid)
	require.NoError(t, err)

	// Make sure that the new canonical chain is longer than the previous one so the reorg is visible to the detector
	header3AfterReorg := clientL1.Commit() // Next block 3 after reorg on block 2
	require.NotEqual(t, header3Reorged.Hash(), header3AfterReorg)
	header4AfterReorg := clientL1.Commit() // Block 4
	require.NotEqual(t, header4Reorged.Hash(), header4AfterReorg)
	clientL1.Commit() // Block 5

	// Expect reorg on added blocks 3 -> all further blocks should be removed
	select {
	case firstReorgedBlock := <-reorgSub.ReorgedBlock:
		reorgSub.ReorgProcessed <- true
		require.Equal(t, header3Reorged.Number.Uint64(), firstReorgedBlock)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for reorg")
	}

	// just wait a little for completion
	time.Sleep(time.Second / 5)

	reorgDetector.trackedBlocksLock.Lock()
	headersList, ok := reorgDetector.trackedBlocks[subID]
	reorgDetector.trackedBlocksLock.Unlock()
	require.True(t, ok)
	require.Equal(t, 2, headersList.len()) // Only blocks 1 and 2 left
	actualHeader1, err := headersList.get(1)
	require.NoError(t, err)
	require.Equal(t, header1.Hash(), actualHeader1.Hash)
	actualHeader2, err := headersList.get(2)
	require.NoError(t, err)
	require.Equal(t, header2.Hash(), actualHeader2.Hash)
}

func TestGetTrackedBlocks(t *testing.T) {
	clientL1 := simulated.NewBackend(nil, simulated.WithBlockGasLimit(10000000))
	testDir := path.Join(t.TempDir(), "reorgdetector_TestGetTrackedBlocks.sqlite")
	reorgDetector, err := New(etherman.NewDefaultEthClient(clientL1.Client(), nil, nil), Config{
		DBPath:              testDir,
		CheckReorgsInterval: cfgtypes.NewDuration(time.Millisecond * 100),
	}, L1)
	require.NoError(t, err)

	t.Run("Initial empty tracked blocks", func(t *testing.T) {
		list, err := reorgDetector.getTrackedBlocks()
		require.NoError(t, err)
		require.Empty(t, list, "Expected no tracked blocks at initialization")
	})

	t.Run("Tracked blocks for subscriber Foo", func(t *testing.T) {
		headerFoo2 := Header{Num: 2, Hash: common.HexToHash("foofoo")}
		err := reorgDetector.saveTrackedBlock("Foo", headerFoo2)
		require.NoError(t, err)

		headerFoo3 := Header{Num: 3, Hash: common.HexToHash("foofoofoo")}
		err = reorgDetector.saveTrackedBlock("Foo", headerFoo3)
		require.NoError(t, err)

		expectedHeadersFoo := map[uint64]Header{
			2: headerFoo2,
			3: headerFoo3,
		}
		expectedList := map[string]*headersList{
			"Foo": {headers: expectedHeadersFoo},
		}

		list, err := reorgDetector.getTrackedBlocks()
		require.NoError(t, err)
		require.Equal(t, expectedList, list, "Unexpected tracked blocks for subscriber 'Foo'")
	})

	t.Run("Tracked blocks for subscribers Foo and Bar", func(t *testing.T) {
		headerBar2 := Header{Num: 2, Hash: common.HexToHash("barbar")}
		err := reorgDetector.saveTrackedBlock("Bar", headerBar2)
		require.NoError(t, err)

		expectedList := map[string]*headersList{
			"Bar": {
				headers: map[uint64]Header{
					2: headerBar2,
				},
			},
			"Foo": {
				headers: map[uint64]Header{
					2: {Num: 2, Hash: common.HexToHash("foofoo")},
					3: {Num: 3, Hash: common.HexToHash("foofoofoo")},
				},
			},
		}

		list, err := reorgDetector.getTrackedBlocks()
		require.NoError(t, err)
		require.Equal(t, expectedList, list, "Unexpected tracked blocks after adding subscriber 'Bar'")
	})

	t.Run("Tracked blocks for subscribers Foo, Bar and Zzz", func(t *testing.T) {
		headerZzz6 := Header{Num: 6, Hash: common.HexToHash("zzzzzz")}
		err := reorgDetector.saveTrackedBlock("Zzz", headerZzz6)
		require.NoError(t, err)

		expectedList := map[string]*headersList{
			"Bar": {
				headers: map[uint64]Header{
					2: {Num: 2, Hash: common.HexToHash("barbar")},
				},
			},
			"Foo": {
				headers: map[uint64]Header{
					2: {Num: 2, Hash: common.HexToHash("foofoo")},
					3: {Num: 3, Hash: common.HexToHash("foofoofoo")},
				},
			},
			"Zzz": {
				headers: map[uint64]Header{
					6: headerZzz6,
				},
			},
		}

		list, err := reorgDetector.getTrackedBlocks()
		require.NoError(t, err)
		require.Equal(t, expectedList, list, "Unexpected tracked blocks after adding subscriber 'Zzz'")
	})

	t.Run("Load tracked headers updates subscriptions", func(t *testing.T) {
		require.NoError(t, reorgDetector.loadTrackedHeaders())
		_, ok := reorgDetector.subscriptions["Foo"]
		require.True(t, ok, "Expected subscription for 'Foo'")
		_, ok = reorgDetector.subscriptions["Bar"]
		require.True(t, ok, "Expected subscription for 'Bar'")
		_, ok = reorgDetector.subscriptions["Zzz"]
		require.True(t, ok, "Expected subscription for 'Zzz'")
	})
}

func TestNotSubscribed(t *testing.T) {
	clientL1 := simulated.NewBackend(nil, simulated.WithBlockGasLimit(10000000))
	testDir := path.Join(t.TempDir(), "reorgdetectorTestNotSubscribed.sqlite")
	reorgDetector, err := New(etherman.NewDefaultEthClient(clientL1.Client(), nil, nil),
		Config{DBPath: testDir, CheckReorgsInterval: cfgtypes.NewDuration(time.Millisecond * 100)}, L1)
	require.NoError(t, err)
	err = reorgDetector.AddBlockToTrack(context.Background(), "foo", 1, common.Hash{})
	require.True(t, strings.Contains(err.Error(), "is not subscribed"))
}

func TestDetectReorgs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	syncerID := "test-syncer"
	trackedBlock := &aggkittypes.BlockHeader{Number: 9}

	t.Run("Block not finalized", func(t *testing.T) {
		t.Parallel()

		lastFinalizedBlock := &aggkittypes.BlockHeader{Number: 8}
		client := aggkittypesmocks.NewBaseEthereumClienter(t)
		client.EXPECT().CustomHeaderByNumber(ctx, &aggkittypes.FinalizedBlock).Return(lastFinalizedBlock, nil).Maybe()
		client.EXPECT().CustomHeaderByNumber(ctx, aggkittypes.NewBlockNumber(trackedBlock.Number)).Return(trackedBlock, nil).Maybe()

		testDir := path.Join(t.TempDir(), "reorgdetectorTestDetectReorgs.sqlite")
		reorgDetector, err := New(client, Config{DBPath: testDir, CheckReorgsInterval: cfgtypes.NewDuration(time.Millisecond * 100)}, L1)
		require.NoError(t, err)

		_, err = reorgDetector.Subscribe(syncerID)
		require.NoError(t, err)
		require.NoError(t, reorgDetector.AddBlockToTrack(ctx, syncerID, trackedBlock.Number, trackedBlock.Hash))

		require.NoError(t, reorgDetector.detectReorgInTrackedList(ctx))

		trackedBlocks, err := reorgDetector.getTrackedBlocks()
		require.NoError(t, err)
		require.Equal(t, 1, len(trackedBlocks))

		syncerTrackedBlocks, ok := trackedBlocks[syncerID]
		require.True(t, ok)
		require.Equal(t, 1, syncerTrackedBlocks.len())
	})

	t.Run("Block finalized", func(t *testing.T) {
		t.Parallel()

		lastFinalizedBlock := trackedBlock
		client := aggkittypesmocks.NewBaseEthereumClienter(t)
		client.EXPECT().CustomHeaderByNumber(ctx, &aggkittypes.FinalizedBlock).Return(lastFinalizedBlock, nil).Maybe()
		client.EXPECT().CustomHeaderByNumber(ctx, aggkittypes.NewBlockNumber(trackedBlock.Number)).Return(trackedBlock, nil).Maybe()

		testDir := path.Join(t.TempDir(), "reorgdetectorTestDetectReorgs.sqlite")
		reorgDetector, err := New(client, Config{DBPath: testDir, CheckReorgsInterval: cfgtypes.NewDuration(time.Millisecond * 100)}, L1)
		require.NoError(t, err)

		_, err = reorgDetector.Subscribe(syncerID)
		require.NoError(t, err)
		require.NoError(t, reorgDetector.AddBlockToTrack(ctx, syncerID, trackedBlock.Number, trackedBlock.Hash))

		require.NoError(t, reorgDetector.detectReorgInTrackedList(ctx))

		trackedBlocks, err := reorgDetector.getTrackedBlocks()
		require.NoError(t, err)
		require.Equal(t, 0, len(trackedBlocks))
	})

	t.Run("Reorg happened", func(t *testing.T) {
		t.Parallel()

		lastFinalizedBlock := &aggkittypes.BlockHeader{Number: 5, Hash: common.HexToHash("0x1")}
		reorgedTrackedBlock := &aggkittypes.BlockHeader{Number: trackedBlock.Number, Hash: common.HexToHash("0x2")} // Different hash

		client := aggkittypesmocks.NewBaseEthereumClienter(t)
		client.EXPECT().CustomHeaderByNumber(ctx, &aggkittypes.FinalizedBlock).Return(lastFinalizedBlock, nil).Maybe()
		client.EXPECT().CustomHeaderByNumber(ctx, aggkittypes.NewBlockNumber(trackedBlock.Number)).Return(reorgedTrackedBlock, nil).Maybe()

		testDir := path.Join(t.TempDir(), "reorgdetectorTestDetectReorgs.sqlite")
		reorgDetector, err := New(client, Config{DBPath: testDir, CheckReorgsInterval: cfgtypes.NewDuration(time.Millisecond * 100)}, L1)
		require.NoError(t, err)

		subscription, err := reorgDetector.Subscribe(syncerID)
		require.NoError(t, err)

		var wg sync.WaitGroup

		wg.Add(1)
		go func() {
			<-subscription.ReorgedBlock
			subscription.ReorgProcessed <- true

			wg.Done()
		}()

		require.NoError(t, reorgDetector.AddBlockToTrack(ctx, syncerID, trackedBlock.Number, trackedBlock.Hash))

		require.NoError(t, reorgDetector.detectReorgInTrackedList(ctx))

		wg.Wait() // we wait here to make sure the reorg is processed

		trackedBlocks, err := reorgDetector.getTrackedBlocks()
		require.NoError(t, err)
		require.Equal(t, 0, len(trackedBlocks)) // shouldn't be any since a reorg happened on that block
	})
}

func TestLoadTrackedHeaders_ConcurrentWithSaveTrackedBlock(t *testing.T) {
	clientL1 := simulated.NewBackend(nil, simulated.WithBlockGasLimit(10000000))
	testDir := path.Join(t.TempDir(), "reorgdetectorTestConcurrentSave.sqlite")
	reorgDetector, err := New(etherman.NewDefaultEthClient(clientL1.Client(), nil, nil), Config{
		DBPath:              testDir,
		CheckReorgsInterval: cfgtypes.NewDuration(100 * time.Millisecond),
	}, L1)
	require.NoError(t, err)

	var wg sync.WaitGroup
	numSaves := 20
	numLoads := 20

	wg.Add(2)

	// Goroutine for saving tracked blocks
	go func() {
		defer wg.Done()
		for i := range numSaves {
			header := Header{
				Num:  uint64(i),
				Hash: common.BigToHash(big.NewInt(int64(i))),
			}
			err := reorgDetector.saveTrackedBlock("sub", header)
			require.NoError(t, err)
			time.Sleep(5 * time.Millisecond)
		}
	}()

	// Goroutine for loading tracked headers (rebuilds in-memory maps)
	go func() {
		defer wg.Done()
		for range numLoads {
			err := reorgDetector.loadTrackedHeaders()
			require.NoError(t, err)
			time.Sleep(7 * time.Millisecond)
		}
	}()

	wg.Wait()

	// Final verification
	reorgDetector.trackedBlocksLock.RLock()
	defer reorgDetector.trackedBlocksLock.RUnlock()
	tracked, ok := reorgDetector.trackedBlocks["sub"]
	require.True(t, ok)
	require.GreaterOrEqual(t, len(tracked.getSorted()), 1)
}

func TestGetTrackedBlockByBlockNumber(t *testing.T) {
	ctx := context.Background()
	clientL1 := simulated.NewBackend(nil, simulated.WithBlockGasLimit(10000000))
	testDir := path.Join(t.TempDir(), "reorgdetectorTestGetTrackedBlockByBlockNumber.sqlite")

	reorgDetector, err := New(etherman.NewDefaultEthClient(clientL1.Client(), nil, nil), Config{
		DBPath:              testDir,
		CheckReorgsInterval: cfgtypes.NewDuration(time.Millisecond * 100),
	}, L1)
	require.NoError(t, err)

	syncerID := "test-syncer"
	_, err = reorgDetector.Subscribe(syncerID)
	require.NoError(t, err)

	// Test subscriber not found
	header, err := reorgDetector.GetTrackedBlockByBlockNumber("non-existent-syncer", 1)
	require.Error(t, err)
	require.Nil(t, header)
	require.ErrorIs(t, err, ErrSubscriberNotFound)
	require.NotErrorIs(t, err, db.ErrNotFound)

	// Test block number not found for existing subscriber
	testHeader := Header{Num: 5, Hash: common.BigToHash(big.NewInt(5))}
	err = reorgDetector.AddBlockToTrack(ctx, syncerID, testHeader.Num, testHeader.Hash)
	require.NoError(t, err)

	header, err = reorgDetector.GetTrackedBlockByBlockNumber(syncerID, 10)
	require.Error(t, err)
	require.Nil(t, header)
	require.Equal(t, db.ErrNotFound, err)

	// Test successful retrieval
	header, err = reorgDetector.GetTrackedBlockByBlockNumber(syncerID, 5)
	require.NoError(t, err)
	require.NotNil(t, header)
	require.Equal(t, testHeader.Num, header.Num)
	require.Equal(t, testHeader.Hash, header.Hash)
}

func TestGetDB(t *testing.T) {
	clientL1 := simulated.NewBackend(nil, simulated.WithBlockGasLimit(10000000))
	testDir := path.Join(t.TempDir(), "reorgdetectorTestGetDB.sqlite")

	reorgDetector, err := New(etherman.NewDefaultEthClient(clientL1.Client(), nil, nil), Config{
		DBPath:              testDir,
		CheckReorgsInterval: cfgtypes.NewDuration(time.Millisecond * 100),
	}, L1)
	require.NoError(t, err)

	db := reorgDetector.GetDB()
	require.NotNil(t, db)

	err = db.Ping()
	require.NoError(t, err)
}

func TestUnsubscribe(t *testing.T) {
	ctx := context.Background()
	clientL1 := simulated.NewBackend(nil, simulated.WithBlockGasLimit(10000000))
	cfg := Config{
		DBPath:              path.Join(t.TempDir(), "reorgdetectorTestUnsubscribe.sqlite"),
		CheckReorgsInterval: cfgtypes.NewDuration(time.Millisecond * 100),
	}
	reorgDetector, err := New(etherman.NewDefaultEthClient(clientL1.Client(), nil, nil), cfg, L1)
	require.NoError(t, err)

	const removedID, keptID = "removed-syncer", "kept-syncer"
	for _, id := range []string{removedID, keptID} {
		_, err = reorgDetector.Subscribe(id)
		require.NoError(t, err)
		require.NoError(t, reorgDetector.AddBlockToTrack(ctx, id, 5, common.BigToHash(big.NewInt(5))))
	}

	require.NoError(t, reorgDetector.Unsubscribe(removedID))
	// It is a no-op for an id that is not subscribed
	require.NoError(t, reorgDetector.Unsubscribe(removedID))
	require.NoError(t, reorgDetector.Unsubscribe("unknown-syncer"))

	_, err = reorgDetector.GetTrackedBlockByBlockNumber(removedID, 5)
	require.ErrorIs(t, err, ErrSubscriberNotFound)
	require.NotContains(t, reorgDetector.getSubscriberIDs(), removedID)
	header, err := reorgDetector.GetTrackedBlockByBlockNumber(keptID, 5)
	require.NoError(t, err)
	require.Equal(t, uint64(5), header.Num)

	// The tracked blocks are also removed from the DB, so they are not loaded as a subscription again
	reloaded, err := New(etherman.NewDefaultEthClient(clientL1.Client(), nil, nil), cfg, L1)
	require.NoError(t, err)
	require.NoError(t, reloaded.loadTrackedHeaders())
	require.Equal(t, []string{keptID}, reloaded.getSubscriberIDs())

	// A nil reorg detector has nothing to remove
	var nilReorgDetector *ReorgDetector
	require.NoError(t, nilReorgDetector.Unsubscribe(removedID))
}
