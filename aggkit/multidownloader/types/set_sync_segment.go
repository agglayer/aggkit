package types

import (
	"fmt"
	"math"
	"strings"

	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
)

var (
	ErrFinished = fmt.Errorf("no more segments to sync")
)

type SetSyncSegment struct {
	segments []*SyncSegment
}

// String returns a string representation of the SetSyncSegment
func (s *SetSyncSegment) String() string {
	var builder strings.Builder
	builder.WriteString("SetSyncSegment: ")
	for i, segment := range s.segments {
		fmt.Fprintf(&builder, "SyncSegment[%d]=%s\n", i, segment.BlockRange.String())
	}
	return builder.String()
}

// NewSetSyncSegment creates a new empty SetSyncSegment
func NewSetSyncSegment() SetSyncSegment {
	return SetSyncSegment{
		segments: []*SyncSegment{},
	}
}

// NewSetSyncSegmentFromLogQuery creates a new SetSyncSegment from a LogQuery
func NewSetSyncSegmentFromLogQuery(logQuery *LogQuery) (SetSyncSegment, error) {
	set := NewSetSyncSegment()
	for _, addr := range logQuery.Addrs {
		segment := SyncSegment{
			ContractAddr: addr,
			BlockRange:   logQuery.BlockRange,
		}
		set.Add(segment)
	}
	return set, nil
}

// Add adds a new SyncSegment to the SetSyncSegment, merging block ranges
// if the contract address already exists
func (s *SetSyncSegment) Add(segment SyncSegment) {
	// Check if exists
	current, exists := s.GetByContract(segment.ContractAddr)
	if !exists {
		// Add new segment
		s.segments = append(s.segments, &segment)
		return
	}
	// Merge syncers
	var newBlockRange aggkitcommon.BlockRange
	if current.BlockRange.IsEmpty() {
		newBlockRange = segment.BlockRange
	} else {
		newBlockRange = current.BlockRange.Extend(segment.BlockRange)
	}
	s.UpdateBlockRange(&current, newBlockRange)
}

// GetByContract returns the SyncSegment for the given contract address
// it returns true if it exists, otherwise it returns false
func (s *SetSyncSegment) GetByContract(addr common.Address) (SyncSegment, bool) {
	if s == nil {
		return SyncSegment{}, false
	}
	for _, segment := range s.segments {
		if segment.ContractAddr == addr {
			return *segment, true
		}
	}
	return SyncSegment{}, false
}

// SubtractSegments removes the block ranges defined in segments from the current SetSyncSegment
// This is the pending data to synchronize
func (f *SetSyncSegment) SubtractSegments(segments *SetSyncSegment) error {
	if f == nil || segments == nil {
		return nil
	}
	newSegments := f.Clone()
	for _, segment := range segments.segments {
		previousSegment, exists := newSegments.GetByContract(segment.ContractAddr)
		if exists && !previousSegment.IsEmpty() {
			brs := previousSegment.BlockRange.Subtract(segment.BlockRange)
			switch len(brs) {
			case 0:
				newSegments.Empty(&previousSegment)
			case 1:
				newSegments.UpdateBlockRange(&previousSegment, brs[0])
			default:
				return fmt.Errorf("setSyncSegment.SubtractSegments: cannot split segment for %s into multiple ranges  %+v",
					segment.String(), brs)
			}
		}
	}
	f.segments = newSegments.segments
	return nil
}

// SubtractLogQuery removes the block ranges defined in the logQuery from the current SetSyncSegment
// This is used to update the pendingSync after doing a FilterLogs query
func (f *SetSyncSegment) SubtractLogQuery(logQuery *LogQuery) error {
	if logQuery == nil {
		return nil
	}
	newSegments, err := NewSetSyncSegmentFromLogQuery(logQuery)
	if err != nil {
		return err
	}
	return f.SubtractSegments(&newSegments)
}
func isIncluded(ranges []aggkitcommon.BlockRange, br aggkitcommon.BlockRange) bool {
	for _, r := range ranges {
		if r.Contains(br) {
			return true
		}
	}
	return false
}

// TotalBlocks returns the total number pending blocks to synchronize
func (f *SetSyncSegment) TotalBlocks() uint64 {
	if f == nil || len(f.segments) == 0 {
		return 0
	}
	expanded := make([]aggkitcommon.BlockRange, 0, len(f.segments))
	// Add first segment
	expanded = append(expanded, f.segments[0].BlockRange)
	for _, segment := range f.segments[1:] {
		newExpanded := make([]aggkitcommon.BlockRange, 0, len(expanded))
		for _, br := range expanded {
			merged := br.Merge(segment.BlockRange)
			for _, m := range merged {
				if !isIncluded(newExpanded, m) {
					newExpanded = append(newExpanded, m)
				}
			}
		}
		expanded = newExpanded
	}
	total := uint64(0)
	for _, br := range expanded {
		total += br.CountBlocks()
	}
	return total
}

// GetTargetToBlockTags returns the list of TargetToBlock tags in the
// SetSyncSegment witout duplicates
func (f *SetSyncSegment) GetTargetToBlockTags() []aggkittypes.BlockNumberFinality {
	if f == nil {
		return nil
	}
	result := make([]aggkittypes.BlockNumberFinality, 0, len(f.segments))
	for _, segment := range f.segments {
		// if it's already in list don't add it again
		exists := false
		for _, existing := range result {
			if existing == segment.TargetToBlock {
				exists = true
				break
			}
		}
		if !exists {
			result = append(result, segment.TargetToBlock)
		}
	}
	return result
}

// IsAvailable checks if the required LogQuery data is already synced
func (f *SetSyncSegment) IsAvailable(query LogQuery) bool {
	if f == nil {
		return false
	}
	for _, addr := range query.Addrs {
		segment, exists := f.GetByContract(addr)
		if !exists || !segment.BlockRange.Contains(query.BlockRange) {
			return false
		}
	}
	return true
}

// IsPartiallyAvailable checks if some part of the LogQuery is already synced
// always starting from FromBlock
// If there are any data avaible, it returns true and the LogQuery with the available data
func (f *SetSyncSegment) IsPartiallyAvailable(query LogQuery) (bool, *LogQuery) {
	if f == nil || len(query.Addrs) == 0 {
		return false, nil
	}

	// Find the maximum contiguous range starting from FromBlock that is available
	// for all addresses in the query
	var maxAvailableToBlock *uint64

	for _, addr := range query.Addrs {
		segment, exists := f.GetByContract(addr)
		if !exists {
			// If any address is not synced at all, nothing is available
			return false, nil
		}

		// Calculate the intersection between the segment and the query range
		intersection := segment.BlockRange.Intersect(query.BlockRange)
		if intersection.IsEmpty() {
			// If there's no overlap, nothing is available
			return false, nil
		}

		// Check if the intersection starts at FromBlock
		// If not, there's a gap at the beginning, so nothing is available
		if intersection.FromBlock != query.BlockRange.FromBlock {
			return false, nil
		}

		// Update the minimum ToBlock (the bottleneck across all addresses)
		if maxAvailableToBlock == nil || intersection.ToBlock < *maxAvailableToBlock {
			maxAvailableToBlock = &intersection.ToBlock
		}
	}

	if maxAvailableToBlock == nil {
		return false, nil
	}

	// Create the available LogQuery
	availableQuery := &LogQuery{
		Addrs: query.Addrs,
		BlockRange: aggkitcommon.NewBlockRange(
			query.BlockRange.FromBlock,
			*maxAvailableToBlock,
		),
	}

	return true, availableQuery
}

// NextQuery generates the next LogQuery to sync.
//
// It plans along the boundaries of the active contract set instead of always
// starting a fixed-size chunk at the lowest pending FromBlock:
//
//   - the query starts at the lowest NON-EMPTY pending FromBlock;
//   - the query ends before the next boundary where the active set changes:
//     before the next later FromBlock (a new address joins) and at the earliest
//     pending ToBlock among the addresses already active at that start (an
//     address leaves);
//   - the query is additionally bounded by syncBlockChunkSize and, when
//     applyMaxBlockNumber is true, by maxBlockNumber.
//
// Every returned address is pending for the whole returned range, so no address
// is asked to re-sync an already-synced prefix nor for blocks past the end of
// its pending range.
func (f *SetSyncSegment) NextQuery(syncBlockChunkSize uint32,
	maxBlockNumber uint64, applyMaxBlockNumber bool) (*LogQuery, error) {
	if f == nil || len(f.segments) == 0 {
		return nil, ErrFinished
	}
	from, found := f.lowestPendingFromBlock()
	if !found {
		// Every segment is empty: nothing left to sync.
		return nil, ErrFinished
	}
	to := f.pendingQueryEndBlock(from, syncBlockChunkSize, maxBlockNumber, applyMaxBlockNumber)
	if to < from {
		return nil, ErrFinished
	}
	br := aggkitcommon.NewBlockRange(from, to)
	addrs := f.GetAddressesForBlockRange(br)
	if len(addrs) == 0 {
		return nil, fmt.Errorf("INTERNAL ERROR: no addresses found for block range: %s", br.String())
	}
	return &LogQuery{
		Addrs:      addrs,
		BlockRange: br,
	}, nil
}

// lowestPendingFromBlock returns the lowest FromBlock among the non-empty
// segments and whether at least one non-empty segment exists. Empty segments are
// skipped so a finished address cannot shadow pending work in another segment.
func (f *SetSyncSegment) lowestPendingFromBlock() (uint64, bool) {
	if f == nil {
		return 0, false
	}
	var lowest uint64
	found := false
	for _, segment := range f.segments {
		if segment == nil || segment.IsEmpty() {
			continue
		}
		if !found || segment.BlockRange.FromBlock < lowest {
			lowest = segment.BlockRange.FromBlock
			found = true
		}
	}
	return lowest, found
}

// pendingQueryEndBlock computes the last block of a query that starts at `from`
// without crossing any boundary where the active contract set changes. It never
// underflows or overflows.
func (f *SetSyncSegment) pendingQueryEndBlock(from uint64, syncBlockChunkSize uint32,
	maxBlockNumber uint64, applyMaxBlockNumber bool) uint64 {
	to := addChunkSize(from, syncBlockChunkSize)
	if applyMaxBlockNumber && maxBlockNumber < to {
		to = maxBlockNumber
	}
	for _, segment := range f.segments {
		if segment == nil || segment.IsEmpty() {
			continue
		}
		// An address whose pending range starts after `from` joins the active
		// set at its FromBlock: stop right before it.
		if segment.BlockRange.FromBlock > from && segment.BlockRange.FromBlock-1 < to {
			to = segment.BlockRange.FromBlock - 1
		}
		// An address already active at `from` leaves the active set after its
		// pending ToBlock: never query past it.
		if segment.BlockRange.ContainsBlockNumber(from) && segment.BlockRange.ToBlock < to {
			to = segment.BlockRange.ToBlock
		}
	}
	return to
}

// addChunkSize returns from + chunkSize - 1, saturating at math.MaxUint64 so the
// planner never wraps around on overflow.
func addChunkSize(from uint64, chunkSize uint32) uint64 {
	if chunkSize == 0 {
		return from
	}
	increment := uint64(chunkSize) - 1
	if increment > math.MaxUint64-from {
		return math.MaxUint64
	}
	return from + increment
}
func (f *SetSyncSegment) GetHighestBlockNumber() (uint64, aggkittypes.BlockNumberFinality) {
	if f == nil || len(f.segments) == 0 {
		return 0, aggkittypes.LatestBlock
	}
	highest := uint64(0)
	finality := aggkittypes.LatestBlock
	for _, segment := range f.segments {
		if segment.BlockRange.ToBlock > highest {
			highest = segment.BlockRange.ToBlock
			finality = segment.TargetToBlock
		}
	}
	return highest, finality
}

func (f *SetSyncSegment) GetTotalPendingBlockRange() *aggkitcommon.BlockRange {
	if f == nil || len(f.segments) == 0 {
		return nil
	}
	var totalRange *aggkitcommon.BlockRange
	for _, segment := range f.segments {
		// Skip empty segments to avoid creating invalid BlockRanges
		if segment.IsEmpty() {
			continue
		}
		if totalRange == nil {
			br := segment.BlockRange
			totalRange = &br
		} else {
			extended := totalRange.Extend(segment.BlockRange)
			totalRange = &extended
		}
	}
	return totalRange
}

func (f *SetSyncSegment) GetLowestFromBlockSegment() *SyncSegment {
	if f == nil || len(f.segments) == 0 {
		return nil
	}
	var lower *SyncSegment
	for _, segment := range f.segments {
		if lower == nil || segment.BlockRange.FromBlock < lower.BlockRange.FromBlock {
			lower = segment
		}
	}
	return lower.Clone()
}

func (f *SetSyncSegment) GetAddressesForBlockRange(blockRange aggkitcommon.BlockRange) []common.Address {
	addresses := []common.Address{}
	for _, segment := range f.segments {
		if segment.BlockRange.Overlaps(blockRange) {
			addresses = append(addresses, segment.ContractAddr)
		}
	}
	return addresses
}

func (f *SetSyncSegment) GetAddressesForBlock(blockNumber uint64) []common.Address {
	blockRange := aggkitcommon.NewBlockRange(blockNumber, blockNumber)
	return f.GetAddressesForBlockRange(blockRange)
}

func (f *SetSyncSegment) Finished() bool {
	if f == nil || len(f.segments) == 0 {
		return true
	}
	for _, segment := range f.segments {
		if !segment.IsEmpty() {
			return false
		}
	}
	return true
}

func (f *SetSyncSegment) Clone() *SetSyncSegment {
	if f == nil {
		return nil
	}
	newSet := NewSetSyncSegment()
	for _, segment := range f.segments {
		newSet.Add(*segment)
	}
	return &newSet
}

func (f *SetSyncSegment) Empty(segment *SyncSegment) {
	for _, s := range f.segments {
		if s.Equal(*segment) {
			s.Empty()
			return
		}
	}
}

func (f *SetSyncSegment) Remove(segmentToRemove *SyncSegment) {
	if f == nil || segmentToRemove == nil {
		return
	}
	newSegments := []*SyncSegment{}
	for _, s := range f.segments {
		if !s.Equal(*segmentToRemove) {
			newSegments = append(newSegments, s)
		}
	}
	f.segments = newSegments
}

func (f *SetSyncSegment) UpdateBlockRange(segment *SyncSegment, newBlockRange aggkitcommon.BlockRange) {
	if f == nil || segment == nil {
		return
	}
	for _, s := range f.segments {
		if s.Equal(*segment) {
			s.BlockRange = newBlockRange
			return
		}
	}
}

// AddLogQuery adds all segments from the LogQuery to the SetSyncSegment
// used to update the syncedSegments after a successful FilterLogs
func (f *SetSyncSegment) AddLogQuery(logQuery *LogQuery) error {
	if f == nil || logQuery == nil {
		return nil
	}
	for _, addr := range logQuery.Addrs {
		f.Add(SyncSegment{
			ContractAddr: addr,
			BlockRange:   logQuery.BlockRange,
		})
	}
	return nil
}

// SegmentsByContract returns segments for the given contract addresses
func (s *SetSyncSegment) SegmentsByContract(addrs []common.Address) []SyncSegment {
	result := make([]SyncSegment, 0, len(addrs))
	for _, addr := range addrs {
		segment, exists := s.GetByContract(addr)
		if exists {
			result = append(result, segment)
		}
	}
	return result
}

// GetContracts returns the list of contract addresses
// in the SetSyncSegment
func (s *SetSyncSegment) GetContracts() []common.Address {
	contracts := make([]common.Address, 0, len(s.segments))
	for _, segment := range s.segments {
		contracts = append(contracts, segment.ContractAddr)
	}
	return contracts
}

func (s *SetSyncSegment) GetSegments() []SyncSegment {
	res := make([]SyncSegment, 0, len(s.segments))
	for _, segment := range s.segments {
		res = append(res, *segment)
	}
	return res
}
