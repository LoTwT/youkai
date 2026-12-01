package collect

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/scan"
)

func storageBadgeTransientFixture() (*inventoryRun, platform.Frame, PageMatch, int) {
	layout := StorageLayout()
	occupied := make([]bool, len(layout.Slots))
	positions := make([]int, len(layout.Slots))
	listPositions := make([]PositionVerdict, len(layout.Slots))
	for i := range occupied {
		occupied[i] = true
		positions[i] = i%6 + 1
		listPositions[i] = PositionVerdict{Position: positions[i]}
	}
	target := 19
	run := &inventoryRun{
		inv:          &Inventory{Layout: layout},
		geo:          1,
		position:     positions[target],
		filterActive: true,
		rangeProof:   positionRange{Verified: true},
		ledger:       newSlotLedgerWithPositions(layout.Columns, occupied, positions, 1),
	}
	frame := platform.Frame{ID: 2, Geometry: 1, Content: layout.Content, Image: image.NewRGBA(layout.Content)}
	match := PageMatch{
		Page: PageDriveStorage,
		List: &ListEvidence{
			Occupied:  occupied,
			Positions: listPositions,
			Selected:  target,
		},
		Detail: &DetailEvidence{Position: PositionVerdict{Position: positions[target]}},
		Filter: &FilterEvidence{State: FilterActive},
	}
	return run, frame, match, target
}

func TestStorageBadgeTransientRequiresExactScope(t *testing.T) {
	run, frame, match, target := storageBadgeTransientFixture()
	match.List.Positions[20] = PositionVerdict{Conflict: true}
	if !run.storageBadgeTransientFrame(frame, match, target) {
		t.Fatal("non-target conflict inside the proven target action was not recognized")
	}

	for _, tc := range []struct {
		name string
		edit func(*inventoryRun, *platform.Frame, *PageMatch)
	}{
		{"target conflict", func(_ *inventoryRun, _ *platform.Frame, m *PageMatch) {
			m.List.Positions[target] = PositionVerdict{Conflict: true}
		}},
		{"known wrong non-target", func(_ *inventoryRun, _ *platform.Frame, m *PageMatch) {
			m.List.Positions[20] = PositionVerdict{Position: 5}
		}},
		{"occupancy changed", func(_ *inventoryRun, _ *platform.Frame, m *PageMatch) {
			m.List.Occupied[20] = false
		}},
		{"filter changed", func(_ *inventoryRun, _ *platform.Frame, m *PageMatch) {
			m.Filter.State = FilterClear
		}},
		{"page changed", func(_ *inventoryRun, _ *platform.Frame, m *PageMatch) {
			m.Page = PageWarehouse
		}},
		{"selection changed", func(_ *inventoryRun, _ *platform.Frame, m *PageMatch) {
			m.List.Selected = 18
		}},
		{"client changed", func(_ *inventoryRun, f *platform.Frame, _ *PageMatch) {
			f.Content = f.Content.Inset(1)
		}},
		{"all target badges known", func(_ *inventoryRun, _ *platform.Frame, m *PageMatch) {
			m.List.Positions[20] = PositionVerdict{Position: positionsForTest(20)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, frame, match, target := storageBadgeTransientFixture()
			match.List.Positions[20] = PositionVerdict{Conflict: true}
			tc.edit(run, &frame, &match)
			if run.storageBadgeTransientFrame(frame, match, target) {
				t.Fatal("scope violation was accepted as a transient badge frame")
			}
		})
	}
}

func positionsForTest(i int) int { return i%6 + 1 }

func TestStorageBadgeDispositionRejectsBeforeTargetSelection(t *testing.T) {
	run, frame, match, target := storageBadgeTransientFixture()
	match.List.Selected = target - 1
	match.List.Positions[20] = PositionVerdict{Position: 4}
	if unconfirmed, ready, _, err := run.storageBadgeDisposition(frame, platform.Frame{}, nil, match, target, false, false); err == nil {
		t.Fatalf("known wrong badge before target selection was not fatal: unconfirmed=%t ready=%t", unconfirmed, ready)
	}
	match.List.Positions[20] = PositionVerdict{Conflict: true}
	if unconfirmed, _, _, err := run.storageBadgeDisposition(frame, platform.Frame{}, nil, match, target, false, false); err != nil || unconfirmed {
		t.Fatalf("pre-selection conflict = unconfirmed %t err %v, want a plain non-target frame", unconfirmed, err)
	}
}

func TestStorageBadgeDispositionRejectsDetailOrSelectionDrift(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*PageMatch)
	}{
		{"selection returned", func(m *PageMatch) { m.List.Selected = 18 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, frame, match, target := storageBadgeTransientFixture()
			match.List.Positions[20] = PositionVerdict{Conflict: true}
			tc.edit(&match)
			if _, _, _, err := run.storageBadgeDisposition(frame, platform.Frame{}, nil, match, target, true, false); err == nil {
				t.Fatal("drift after target selection was not fatal")
			}
		})
	}
}

func TestStorageBadgeDispositionRejectsNewWrongDetail(t *testing.T) {
	run, frame, match, target := storageBadgeTransientFixture()
	match.List.Positions[20] = PositionVerdict{Conflict: true}
	match.Detail.Position = PositionVerdict{Position: 6}
	baselineDetail := &DetailEvidence{Position: PositionVerdict{Position: 1}}
	if _, _, _, err := run.storageBadgeDisposition(frame, platform.Frame{ID: 1}, baselineDetail, match, target, true, true); err == nil {
		t.Fatal("new wrong detail slot was not fatal")
	}
}

func TestStorageBadgeDispositionRejectsPageDriftAfterTarget(t *testing.T) {
	run, frame, match, target := storageBadgeTransientFixture()
	match.Page = PageWarehouse
	match.List.Positions[20] = PositionVerdict{Conflict: true}
	if _, _, _, err := run.storageBadgeDisposition(frame, platform.Frame{}, nil, match, target, true, false); err == nil {
		t.Fatal("page drift after target selection was not fatal")
	}
}

type badgeTransientSameDetailMatcher struct{ Uncalibrated }

func (badgeTransientSameDetailMatcher) CompareDetail(platform.Frame, platform.Frame) DetailComparison {
	return DetailSame
}

func TestStorageBadgeDispositionAllowsOldDetailDelay(t *testing.T) {
	run, frame, match, target := storageBadgeTransientFixture()
	run.inv.Matcher = badgeTransientSameDetailMatcher{}
	match.List.Positions[20] = PositionVerdict{Conflict: true}
	match.Detail.Position = PositionVerdict{Position: 6}
	if unconfirmed, ready, deferred, err := run.storageBadgeDisposition(frame, platform.Frame{ID: 1}, nil, match, target, true, false); err != nil || unconfirmed || ready || !deferred {
		t.Fatalf("old-detail delay = unconfirmed %t ready %t err %v, want ordinary wait", unconfirmed, ready, err)
	}
}

func TestStorageBadgeDispositionRejectsConfirmedPageChangeBeforeTarget(t *testing.T) {
	run, frame, match, target := storageBadgeTransientFixture()
	match.Page = PageFilterPanel
	match.List = nil
	if _, _, _, err := run.storageBadgeDisposition(frame, platform.Frame{}, nil, match, target, false, false); err == nil {
		t.Fatal("confirmed filter-panel page before target selection was not fatal")
	}
}

func TestStorageBadgeDispositionRejectsBaselineEqualAfterTargetDetail(t *testing.T) {
	run, frame, match, target := storageBadgeTransientFixture()
	match.List.Positions[20] = PositionVerdict{Conflict: true}
	match.Detail.Position = PositionVerdict{Position: 1}
	baselineDetail := &DetailEvidence{Position: PositionVerdict{Position: 1}}
	if _, _, _, err := run.storageBadgeDisposition(frame, platform.Frame{ID: 1}, baselineDetail, match, target, true, true); err == nil {
		t.Fatal("different detail after a confirmed target detail was not fatal")
	}
}

type badgeTransientDifferentDetailMatcher struct{ Uncalibrated }

func (badgeTransientDifferentDetailMatcher) CompareDetail(platform.Frame, platform.Frame) DetailComparison {
	return DetailDifferent
}

func TestStorageBadgeDispositionWaitsWithoutBaselineBadge(t *testing.T) {
	run, frame, match, target := storageBadgeTransientFixture()
	run.inv.Matcher = badgeTransientDifferentDetailMatcher{}
	match.List.Positions[20] = PositionVerdict{Conflict: true}
	match.Detail.Position = PositionVerdict{Position: 6}
	if unconfirmed, ready, deferred, err := run.storageBadgeDisposition(frame, platform.Frame{ID: 1}, nil, match, target, true, false); err != nil || unconfirmed || ready || !deferred {
		t.Fatalf("missing baseline detail = unconfirmed %t ready %t deferred %t err %v, want wait", unconfirmed, ready, deferred, err)
	}
}

func TestStoragePartitionWaitRequiresVerifiedScope(t *testing.T) {
	run, frame, match, target := storageBadgeTransientFixture()
	run.inv.positions = []int{1}
	run.position = 1
	slots := make([]int, len(match.List.Occupied))
	for i := range slots {
		slots[i] = 1
		match.List.Positions[i] = PositionVerdict{Position: 1}
	}
	run.ledger = newSlotLedgerWithPositions(run.inv.Layout.Columns, match.List.Occupied, slots, 1)
	match.Detail.Position = PositionVerdict{Position: 1}
	match.List.Positions[20] = PositionVerdict{Conflict: true}
	m := NewScrollEvidenceMatcher(NewPixelMatcher(StorageLayout(), StorageCalibration()))
	run.inv.Matcher = m
	if run.storageBadgeTransientFrame(frame, match, target) {
		t.Fatal("unverified partition entered the wait")
	}
	m.storagePartitions = 1
	if !run.storageBadgeTransientFrame(frame, match, target) {
		t.Fatal("verified partition did not defer the unreadable non-target badge")
	}
	if run.checkLedgerViewport(match) == nil {
		t.Fatal("unreadable frame satisfied the admission ledger")
	}
	match.List.Positions[20] = PositionVerdict{Position: 2}
	if _, _, _, err := run.storageBadgeDisposition(frame, platform.Frame{}, nil, match, target, true, true); err == nil {
		t.Fatal("known wrong badge was deferred")
	}
	match.List.Positions[20] = PositionVerdict{Position: 1}
	if err := run.checkLedgerViewport(match); err != nil {
		t.Fatal(err)
	}
}

func TestStorageTargetBadgeEarlyDropout(t *testing.T) {
	const target, previous = 27, 26
	for _, tc := range []struct {
		name                    string
		badge                   PositionVerdict
		otherUnreadable         []int
		otherVerdicts           map[int]PositionVerdict
		keepOtherUnreadable     bool
		moved, reuseFrom        uint64
		wantFault, wantDeadline bool
		wantDiagnostic          string
	}{
		{name: "old detail before selection"},
		{name: "unreadable detail at target"},
		{name: "moved on dropout", moved: 2, wantFault: true},
		{name: "moved during pre-selection wait", moved: 3, wantFault: true},
		{name: "conflict", badge: PositionVerdict{Conflict: true}, wantFault: true},
		{name: "wrong digit", badge: PositionVerdict{Position: 2}, wantFault: true},
		{name: "reused dropout", reuseFrom: 2, wantFault: true},
		{name: "reused recovery", reuseFrom: 4, wantDeadline: true},
		{name: "reused recovery with additional dropouts", otherUnreadable: []int{4, 11, 18}, reuseFrom: 4, wantDeadline: true},
		{name: "non-target badge never recovers", otherUnreadable: []int{4, 11, 18}, keepOtherUnreadable: true, wantDeadline: true},
		{name: "non-target conflict", otherUnreadable: []int{4}, otherVerdicts: map[int]PositionVerdict{11: {Conflict: true}}, wantFault: true,
			wantDiagnostic: "unconfirmedSlots=[4] conflictingSlots=[11]"},
		{name: "too many unreadable non-target badges", otherUnreadable: []int{4, 11, 18, 25}, wantFault: true,
			wantDiagnostic: "unconfirmedSlots=[4 11 18 25] conflictingSlots=[]"},
		{name: "non-target contradiction", otherUnreadable: []int{4}, otherVerdicts: map[int]PositionVerdict{11: {Position: 2}}, wantFault: true,
			wantDiagnostic: "non-target cell 11 says slot 2 while the ledger says 6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, occupied, positions, strong := weakSelectionFixture(target)
			positions[target], positions[previous] = 1, 1
			strong.List.Positions[target] = PositionVerdict{Position: 1}
			strong.List.Positions[previous] = PositionVerdict{Position: 1}
			strong.Detail.Position = PositionVerdict{Position: 1}
			preClick := strong
			preList := *strong.List
			preList.Selected = previous
			preClick.List = &preList
			dropout := preClick
			dropoutList := preList
			dropoutList.Positions = slices.Clone(preList.Positions)
			dropoutList.Positions[target] = tc.badge
			for _, slot := range tc.otherUnreadable {
				dropoutList.Positions[slot] = PositionVerdict{}
			}
			for slot, verdict := range tc.otherVerdicts {
				dropoutList.Positions[slot] = verdict
			}
			dropout.List = &dropoutList
			transition := preClick
			if tc.name == "unreadable detail at target" {
				dropoutList.Selected = target
				dropout.Detail = nil
				transition = strong
				transition.Detail = nil
			}
			recovery := strong
			if tc.keepOtherUnreadable {
				list := *strong.List
				list.Positions = slices.Clone(strong.List.Positions)
				list.Positions[tc.otherUnreadable[0]] = PositionVerdict{}
				recovery.List = &list
			}
			baseline := weakSelectionFrame(1, l)
			frames := make([]platform.Frame, 0, 4)
			for id := uint64(2); id <= 5; id++ {
				f := weakSelectionFrame(id, l)
				f.ArrivedAt = baseline.ArrivedAt.Add(time.Duration(id-1) * time.Millisecond)
				f.Reused = tc.reuseFrom != 0 && id >= tc.reuseFrom
				frames = append(frames, f)
			}
			matcher := weakSelectionMatcher{
				pages:  map[uint64]PageMatch{1: preClick, 2: dropout, 3: transition, 4: recovery, 5: recovery},
				thumbs: map[uint64][2]int{tc.moved: {301, 324}},
			}
			run := weakSelectionRunWithMatcher(t, l, occupied, positions, matcher, frames, target)
			out, err := run.awaitDetailFramesAnchored(context.Background(), baseline, preClick.Detail, target, false, nil, true, baseline)
			if tc.wantFault {
				var fault *scan.FaultError
				if !errors.As(err, &fault) || fault.Code != CodePositionLost {
					t.Fatalf("want positionLost, got class=%v err=%v", out.class, err)
				}
				if tc.badge != (PositionVerdict{}) && !strings.Contains(err.Error(), "frame=2 expected=1 got=") {
					t.Fatalf("missing target badge diagnostic: %v", err)
				}
				if tc.moved == 3 && !strings.Contains(err.Error(), "frame 3 changed the target viewport during badge recheck") {
					t.Fatalf("expected movement at frame 3 to end the active recheck: %v", err)
				}
				if tc.wantDiagnostic != "" && !strings.Contains(err.Error(), tc.wantDiagnostic) {
					t.Fatalf("expected %q in fault: %v", tc.wantDiagnostic, err)
				}
				return
			}
			if err != nil || !out.sawTargetBadgeTransient || !out.sawBadgeTransient {
				t.Fatalf("want bounded badge recheck, got class=%v err=%v", out.class, err)
			}
			if tc.wantDeadline {
				if out.class != awaitDeadline || out.badgeRecovered {
					t.Fatalf("incomplete or reused frames ended the wait with class=%v recovered=%t", out.class, out.badgeRecovered)
				}
				return
			}
			if out.class != awaitStable || out.frame.ID != 5 || out.frame.Reused ||
				out.match.List.Positions[target] != (PositionVerdict{Position: 1}) ||
				out.match.Detail.Position != (PositionVerdict{Position: 1}) {
				t.Fatalf("want fresh stable target on frame 5, got class=%v frame=%d", out.class, out.frame.ID)
			}
		})
	}
}

func TestStorageTargetBadgeEarlyDropoutAfterSelectionChange(t *testing.T) {
	const target = 27
	l := StorageLayout()
	m := NewScrollEvidenceMatcher(NewPixelMatcher(l, StorageCalibration()))
	frame := func(id uint64, selected, detailPosition int) platform.Frame {
		f := storageSelectedPatternFrame(l, id, 0, selected, 500, 523)
		paintStorageBadge(l, f, target, 1)
		weakSelectionReviewDetail(m.PixelMatcher, f, detailPosition)
		return f
	}
	baseline := frame(1, target-1, 3)
	baseline.ArrivedAt = time.Now()
	pre := m.Match(baseline)
	for i, pos := range pre.List.Positions {
		if !pre.List.Occupied[i] || !pos.known() {
			t.Fatalf("baseline slot %d must be occupied with a known badge", i)
		}
	}
	otherSlots := []int{4, 11, 24}
	for count := 0; count <= len(otherSlots); count++ {
		t.Run(fmt.Sprintf("%d non-target dropouts", count), func(t *testing.T) {
			first := frame(2, target, 3)
			clearStorageBadge(l, first, target)
			for _, slot := range otherSlots[:count] {
				clearStorageBadge(l, first, slot)
			}
			frames := []platform.Frame{first, frame(3, target, 1), frame(4, target, 1)}
			for i := range frames {
				frames[i].ArrivedAt = baseline.ArrivedAt.Add(time.Duration(i+1) * time.Millisecond)
			}
			if p := m.Match(first); p.Page != PageDriveStorage || p.List.Selected != target || p.List.Positions[target] != (PositionVerdict{}) ||
				p.Detail.Position != pre.Detail.Position || !m.MatchScroll(baseline, first).SelectionConflict {
				t.Fatalf("fixture did not produce a newly selected target with an unreadable badge and the old detail: %s", p.Evidence)
			} else if got := unknownOnlyBadgeCount(*p.List); got != count+1 {
				t.Fatalf("fixture has %d unreadable occupied badges, want %d", got, count+1)
			}
			run := &inventoryRun{
				inv:  &Inventory{Layout: l, Matcher: m, ActionBudget: 30 * time.Second, StableFrames: 2, DetailStableSpan: -1},
				view: &weakSelectionView{frames: frames}, geo: 1, position: 1, filterActive: true,
				rangeProof: positionRange{Verified: true}, ledger: runNewLedger(l, pre),
			}
			out, err := run.awaitDetailFramesAnchored(context.Background(), baseline, pre.Detail, target, false, nil, true, baseline)
			if err != nil || out.class != awaitStable || out.frame.ID != 4 || out.frame.Reused ||
				!out.sawTargetBadgeTransient || !out.sawBadgeTransient {
				t.Fatalf("want stable target on fresh frame 4 after the selection change, got class=%v frame=%d err=%v", out.class, out.frame.ID, err)
			}
			if !slices.Equal(out.match.List.Positions, pre.List.Positions) {
				t.Fatal("admission did not recover every card badge")
			}
		})
	}
}

func TestTargetBadgeViewportSameRejectsInvalidArguments(t *testing.T) {
	l := StorageLayout()
	m := NewScrollEvidenceMatcher(NewPixelMatcher(l, StorageCalibration()))
	f := storageSelectedPatternFrame(l, 1, 0, 26, 500, 523)
	for _, tc := range []struct {
		name    string
		matcher Matcher
		target  int
	}{
		{name: "no matcher", target: 27},
		{name: "nil matcher", matcher: (*ScrollEvidenceMatcher)(nil), target: 27},
		{name: "missing pixel matcher", matcher: &ScrollEvidenceMatcher{}, target: 27},
		{name: "invalid calibration", matcher: &ScrollEvidenceMatcher{PixelMatcher: &PixelMatcher{L: l}}, target: 27},
		{name: "target below bounds", matcher: m, target: -1},
		{name: "target above bounds", matcher: m, target: len(l.Slots)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := &inventoryRun{inv: &Inventory{Layout: l, Matcher: tc.matcher}}
			// Invalid arguments must also be rejected on the immutable-frame fast path.
			if same, why := run.targetBadgeViewportSame(f, f, tc.target); same {
				t.Fatalf("accepted invalid argument: %s", why)
			}
		})
	}
}

func TestDetailViewportSameAcrossSelectionRejectsInvalidArguments(t *testing.T) {
	l := StorageLayout()
	m := NewScrollEvidenceMatcher(NewPixelMatcher(l, StorageCalibration()))
	before := storageSelectedPatternFrame(l, 1, 0, 26, 500, 523)
	after := storageSelectedPatternFrame(l, 2, 0, 27, 500, 523)
	for _, tc := range []struct {
		name             string
		matcher          *ScrollEvidenceMatcher
		before, after    platform.Frame
		previous, target int
	}{
		{"nil matcher", nil, before, after, 26, 27},
		{"missing pixel matcher", &ScrollEvidenceMatcher{}, before, after, 26, 27},
		{"invalid calibration", &ScrollEvidenceMatcher{PixelMatcher: &PixelMatcher{L: l}}, before, after, 26, 27},
		{"missing before frame", m, platform.Frame{}, after, 26, 27},
		{"missing after frame", m, before, platform.Frame{}, 26, 27},
		{"previous below bounds", m, before, after, -1, 27},
		{"previous above bounds", m, before, after, len(l.Slots), 27},
		{"target below bounds", m, before, after, 26, -1},
		{"target above bounds", m, before, after, 26, len(l.Slots)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if same, why := tc.matcher.detailViewportSameAcrossSelection(tc.before, tc.after, tc.previous, tc.target); same {
				t.Fatalf("accepted invalid argument: %s", why)
			}
		})
	}
}
