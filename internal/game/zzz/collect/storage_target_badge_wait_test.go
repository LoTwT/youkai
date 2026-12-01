//go:build page_unknown_trace

package collect

import (
	"context"
	"image"
	"slices"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/platform"
)

type targetBadgeWaitMatcher struct {
	pageUnknownTestMatcher
	verdicts map[uint64]PositionVerdict
	moved    uint64
}

func (m targetBadgeWaitMatcher) Match(f platform.Frame) PageMatch {
	page := m.pageUnknownTestMatcher.Match(f)
	if replacement, ok := m.verdicts[f.ID]; ok {
		list := *page.List
		list.Positions = slices.Clone(list.Positions)
		list.Positions[list.Selected] = replacement
		page.List = &list
	}
	return page
}

func (m targetBadgeWaitMatcher) MatchScroll(_, after platform.Frame) ScrollMatch {
	if after.ID == m.moved {
		return ScrollMatch{Displaced: true, Rows: 1}
	}
	return ScrollMatch{Stationary: true}
}

func (m targetBadgeWaitMatcher) ThumbEdges(platform.Frame) (int, int, bool) {
	return 500, 523, true
}

func TestStorageTargetBadgeWaitRequiresFreshStableRecovery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		verdicts  map[uint64]PositionVerdict
		reused    bool
		moved     uint64
		wantFrame uint64
		wantFault bool
	}{
		{name: "verified new frames", verdicts: map[uint64]PositionVerdict{3: {}}, wantFrame: 6},
		{name: "dropout before verified target detail", verdicts: map[uint64]PositionVerdict{2: {}}, wantFrame: 5},
		{name: "timeout", verdicts: map[uint64]PositionVerdict{3: {}, 4: {}, 5: {}, 6: {}}},
		{name: "reused recovery", verdicts: map[uint64]PositionVerdict{3: {}}, reused: true},
		{name: "conflicting target", verdicts: map[uint64]PositionVerdict{3: {Conflict: true}}, wantFault: true},
		{name: "different target badge", verdicts: map[uint64]PositionVerdict{3: {Position: 2}}, wantFault: true},
		{name: "moved after dropout", verdicts: map[uint64]PositionVerdict{3: {}}, moved: 4, wantFault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames := make([]platform.Frame, 5)
			layout := StorageLayout()
			start := time.Now()
			for i := range frames {
				frames[i] = platform.Frame{ID: uint64(i + 2), ArrivedAt: start.Add(time.Duration(i) * 100 * time.Millisecond), Geometry: 1, Image: image.NewRGBA(layout.Content), Content: layout.Content}
				if tc.reused && i >= 2 {
					frames[i].Reused = true
				}
			}

			run := pageUnknownTestRun(t, frames, 0, t.TempDir())
			const target = 18
			pageUnknownTestUseTarget(run, target, true)
			matcher := run.inv.Matcher.(pageUnknownTestMatcher)
			run.inv.Matcher = targetBadgeWaitMatcher{pageUnknownTestMatcher: matcher, verdicts: tc.verdicts, moved: tc.moved}
			base := pageUnknownTestBaseline()
			base.ArrivedAt = start.Add(-time.Millisecond)
			out, fault := run.awaitNormalTargetDetail(context.Background(), base, nil, target)
			if tc.wantFault {
				if code := faultDiagnosticCode(fault); code != "positionLost" {
					t.Fatalf("fault=%v want positionLost, out class=%v", fault, out.class)
				}
				return
			}
			if fault != nil {
				t.Fatal(fault)
			}
			if !out.sawTargetBadgeTransient {
				t.Fatal("missing bounded target badge recheck")
			}
			if tc.wantFrame != 0 {
				if out.class != awaitStable || out.frame.ID != tc.wantFrame || out.frame.Reused ||
					out.match.List.Positions[target].Position != 1 || out.match.Detail.Position != (PositionVerdict{Position: 1}) {
					t.Fatalf("admission frame %d class %v, want stable frame %d", out.frame.ID, out.class, tc.wantFrame)
				}
			} else if out.class != awaitDeadline {
				t.Fatalf("unproven result class=%v, want deadline", out.class)
			}
		})
	}
}
