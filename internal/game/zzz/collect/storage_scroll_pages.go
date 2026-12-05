package collect

import (
	"image"
	"time"

	"github.com/LoTwT/youkai/internal/platform"
)

func storageScrollEvidenceRegion(l Layout, fast bool) image.Rectangle {
	var region image.Rectangle
	if fast && l.Page == PageDriveStorage && l.Image == image.Pt(ReferenceCanvasWidth, ReferenceCanvasHeight) {
		for _, r := range l.ReadRegions() {
			region = region.Union(r)
		}
	}
	return region
}

type scrollPageSample struct {
	frame platform.Frame
	page  PageMatch
}

// scrollPageCache holds exact matches for one wheel action. The anchors
// survive rotation of the recent frames, which are still processed separately.
type scrollPageCache struct {
	matcher   *PixelMatcher
	before    scrollPageSample
	candidate scrollPageSample
	entries   [3]scrollPageSample
	next      int
}

func (c *scrollPageCache) match(f platform.Frame) PageMatch {
	if f.ID == 0 || f.Image == nil {
		return c.matcher.Match(f)
	}
	if c.before.frame == f {
		return c.before.page
	}
	if c.candidate.frame == f {
		return c.candidate.page
	}
	for _, sample := range c.entries {
		if sample.frame == f {
			return sample.page
		}
	}
	m := c.matcher.Match(f)
	c.entries[c.next] = scrollPageSample{frame: f, page: m}
	c.next = (c.next + 1) % len(c.entries)
	return m
}

func scrollSettled(streak, required int, fast bool, candidate, confirming time.Time) bool {
	return streak >= required && (!fast || confirming.Sub(candidate) >= 45*time.Millisecond)
}
