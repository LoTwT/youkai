package collect

import (
	"image"
	"image/draw"
	_ "image/png"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/LoTwT/youkai/internal/platform"
	"github.com/LoTwT/youkai/internal/storageconfig"
)

func TestStorageDetailROIMatchesSavedFrames(t *testing.T) {
	dirs := os.Getenv("YOUKAI_STORAGE_ROI_REPLAY_DIRS")
	if dirs == "" {
		t.Skip("set YOUKAI_STORAGE_ROI_REPLAY_DIRS to the directories with saved frames")
	}
	m := NewScrollEvidenceMatcher(newPixelMatcher(StorageLayout(), StorageCalibration(), storageconfig.WindowsSettings()))
	fast := *m.PixelMatcher
	fast.fastCardBadges = true
	client := m.L.Content
	region := m.storageEvidence
	if !m.valid || region.Empty() || !region.In(client) || region == client {
		t.Fatalf("invalid capture region %v within %v", region, client)
	}
	var frames, pairs int
	pages := map[PageKind]int{}
	for _, dir := range filepath.SplitList(dirs) {
		files, err := filepath.Glob(filepath.Join(dir, "frame-*.png"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			t.Skipf("no saved drive-storage frames in %s", dir)
		}
		var previous, previousCrop, previousSparse platform.Frame
		for _, path := range files {
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			decoded, _, err := image.Decode(file)
			_ = file.Close()
			if err != nil || decoded.Bounds() != client {
				t.Fatalf("%s: expected a %v game frame: %v", path, client, err)
			}
			full := image.NewRGBA(client)
			draw.Draw(full, client, decoded, client.Min, draw.Src)
			crop := image.NewRGBA(region)
			draw.Draw(crop, region, full, region.Min, draw.Src)
			frames++
			a := platform.Frame{ID: uint64(frames), Geometry: 1, Image: full, Content: client}
			b := a
			b.Image = crop
			sparse := b
			sparse.Image = image.NewRGBA(region)
			sparse.Coverage = &platform.FrameCoverage{Regions: m.storageTiles}
			for _, tile := range m.storageTiles {
				draw.Draw(sparse.Image, tile, full, tile.Min, draw.Src)
			}
			want := m.Match(a)
			pages[want.Page]++
			if got := m.Match(b); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: full and cropped page evidence differs: %s / %s", path, want.Evidence, got.Evidence)
			}
			if got := m.Match(sparse); !reflect.DeepEqual(got, want) ||
				!reflect.DeepEqual(fast.storageMatchDetailed(sparse), fast.storageMatchDetailed(a)) {
				t.Fatalf("%s: sparse desktop regions changed the frame verdict: %s", path, got.Evidence)
			}
			if !reflect.DeepEqual(m.storageMatchDetailed(a), m.storageMatchDetailed(b)) {
				t.Fatalf("%s: full and cropped private detail evidence differs", path)
			}
			if !reflect.DeepEqual(fast.storageMatchDetailed(a), fast.storageMatchDetailed(b)) {
				t.Fatalf("%s: cropped fast badge evidence differs", path)
			}
			if want.Page == PageDriveStorage && want.List != nil {
				anchor := &storageBadgeAnchor{frame: a, list: fast.storageMatchDetailed(a).List, target: want.List.Selected}
				if got := fast.storageMatchWithBadgeAnchor(b, anchor); !reflect.DeepEqual(got, fast.storageMatchDetailed(b)) {
					t.Fatalf("%s: focused matcher changed the crop verdict", path)
				}
				if previous.ID != 0 {
					anchor.frame = previous
					anchor.list = fast.storageMatchDetailed(previous).List
					if anchor.list != nil && !reflect.DeepEqual(fast.storageMatchWithBadgeAnchor(b, anchor), fast.storageMatchDetailed(b)) {
						t.Fatalf("%s: a preceding-frame badge anchor changed the verdict", path)
					}
				}
			}
			as, ae, aok := m.ThumbEdges(a)
			bs, be, bok := m.ThumbEdges(b)
			if as != bs || ae != be || aok != bok {
				t.Fatalf("%s: cropped scrollbar evidence differs", path)
			}
			if previous.ID != 0 {
				pairs++
				moved, why := m.zeroShiftMovement(previous, a)
				cropMoved, cropWhy := m.zeroShiftMovement(previousCrop, b)
				if !reflect.DeepEqual(m.MatchScroll(previous, a), m.MatchScroll(previousCrop, b)) ||
					moved != cropMoved || why != cropWhy ||
					m.CompareDetail(previous, a) != m.CompareDetail(previousCrop, b) ||
					m.CompareDetail(previous, a) != m.CompareDetail(previous, b) ||
					!reflect.DeepEqual(m.MatchScroll(previous, a), m.MatchScroll(previousSparse, sparse)) ||
					m.CompareDetail(previous, a) != m.CompareDetail(previousSparse, sparse) {
					t.Fatalf("%s: cropped pairs changed scroll or detail-stability evidence", path)
				}
			}
			previous, previousCrop, previousSparse = a, b, sparse
		}
	}
	if pages[PageDriveStorage] == 0 || pairs == 0 {
		t.Fatalf("expected real drive-storage pages and sequential samples, got %v, %d pairs", pages, pairs)
	}
	t.Logf("region=%v size=%dx%d client=%v area_reduction=%.2f%% frames=%d sequential_pairs=%d pages=%v",
		region, region.Dx(), region.Dy(), client,
		100*(1-float64(region.Dx()*region.Dy())/float64(client.Dx()*client.Dy())),
		frames, pairs, pages)
}

func TestStorageDetailROIRejectsMissingEvidence(t *testing.T) {
	m := newPixelMatcher(StorageLayout(), StorageCalibration(), storageconfig.WindowsSettings())
	rect := m.storageEvidence
	f := platform.Frame{ID: 1, Content: m.L.Content, Image: image.NewRGBA(rect)}
	if !m.frameFits(f) {
		t.Fatal("all declared evidence is captured")
	}
	rect.Min.X++
	f.Image = image.NewRGBA(rect)
	if m.frameFits(f) || m.Match(f).Page != PageUnknown {
		t.Fatal("a region missing a declared column must be rejected")
	}
	f.Image = image.NewRGBA(m.storageEvidence)
	f.Coverage = &platform.FrameCoverage{Regions: m.storageTiles}
	if !m.frameFits(f) {
		t.Fatal("the capture plan must cover every calibrated read")
	}
	f.Coverage = &platform.FrameCoverage{Regions: m.storageTiles[1:]}
	if m.frameFits(f) {
		t.Fatal("the full-size bounding image cannot hide a missing tile")
	}
}
