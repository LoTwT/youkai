package agentavatars

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	xdraw "golang.org/x/image/draw"

	"github.com/LoTwT/youkai/internal/game/zzz"
)

// TestEmbeddedAvatarCatalog pins the embedded set to the 3.4 catalog:
// 65 default + 29 skin decodable 142x142 circular icons (94 total), one file
// per catalog association with no orphans, < 2 MiB total, and no cross-AgentID
// duplicate masked portraits.
func TestEmbeddedAvatarCatalog(t *testing.T) {
	agents := zzz.Agents()
	if len(agents) != 65 {
		t.Fatalf("catalog has %d agents, want 65", len(agents))
	}
	catalogFiles := make(map[string]bool)
	skinCount := 0
	for _, agent := range agents {
		if agent.Avatar == "" {
			t.Fatalf("agent %d (%s) has no embedded avatar", agent.ID, agent.Name)
		}
		if !HasAvatar(agent.ID) {
			t.Fatalf("HasAvatar(%d) = false for catalog avatar %q", agent.ID, agent.Avatar)
		}
		img, ok := AvatarImage(agent.ID)
		if !ok {
			t.Fatalf("AvatarImage(%d) failed", agent.ID)
		}
		if got := img.Bounds().Size(); got != image.Pt(assetSize, assetSize) {
			t.Fatalf("agent %d avatar is %v, want %dx%d", agent.ID, got, assetSize, assetSize)
		}
		catalogFiles[agent.Avatar+".webp"] = true
		for _, skin := range zzz.AgentSkinAvatars(agent.ID) {
			skinImg, ok := AssetImage(skin)
			if !ok {
				t.Fatalf("AssetImage(%q) for agent %d failed", skin, agent.ID)
			}
			if got := skinImg.Bounds().Size(); got != image.Pt(assetSize, assetSize) {
				t.Fatalf("agent %d skin %s is %v, want %dx%d", agent.ID, skin, got, assetSize, assetSize)
			}
			if catalogFiles[skin+".webp"] {
				t.Fatalf("duplicate catalog asset %s", skin)
			}
			catalogFiles[skin+".webp"] = true
			skinCount++
		}
	}
	if skinCount != 29 {
		t.Fatalf("skin asset count = %d, want 29", skinCount)
	}
	const wantTotal = 65 + 29
	if got := EmbeddedAssetCount(); got != wantTotal {
		t.Fatalf("embedded files = %d, want %d", got, wantTotal)
	}
	m, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if m.defaultCount != 65 || len(m.assets) != wantTotal {
		t.Fatalf("matcher loaded %d defaults / %d total, want 65 / %d", m.defaultCount, len(m.assets), wantTotal)
	}
	if len(m.crossIDPeers) != 0 || len(m.legacyCrossIDPeers) != 0 {
		t.Fatalf("unexpected cross-AgentID duplicate embedded portraits: fixed=%v legacy=%v",
			m.crossIDPeers, m.legacyCrossIDPeers)
	}
	var maxCross float64
	var maxA, maxB string
	for i := 0; i < len(m.assets); i++ {
		for j := i + 1; j < len(m.assets); j++ {
			if m.assets[i].id == m.assets[j].id {
				continue
			}
			if corr := dotFloat32(m.assets[i].packed, m.assets[j].packed) / 4; corr > maxCross {
				maxCross = corr
				maxA, maxB = m.assets[i].name, m.assets[j].name
			}
		}
	}
	if maxCross >= FixedMinSideScore {
		t.Fatalf("cross-AgentID template correlation %.4f (%s vs %s) >= FixedMinSideScore %.2f", maxCross, maxA, maxB, FixedMinSideScore)
	}
	t.Logf("max cross-AgentID pairwise correlation across %d templates: %.4f (%s vs %s)", len(m.assets), maxCross, maxA, maxB)

	entries, err := embedded.ReadDir(assetDir)
	if err != nil {
		t.Fatalf("read embedded assets: %v", err)
	}
	var total int
	for _, entry := range entries {
		if !catalogFiles[entry.Name()] {
			t.Fatalf("embedded file %s has no catalog entry", entry.Name())
		}
		data, err := embedded.ReadFile(assetDir + "/" + entry.Name())
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		total += len(data)
	}
	if total >= 2<<20 {
		t.Fatalf("embedded avatars are %d bytes, want < 2 MiB", total)
	}
}

// TestSyntheticMatchesEveryAvailableAgent scales each embedded default icon
// into the legacy detail/list crop geometry, adds deterministic ±3 noise,
// and requires legacy Match to return exactly that id for all 65 agents.
func TestSyntheticMatchesEveryAvailableAgent(t *testing.T) {
	m, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	minScore, minID := 1.0, 0
	for _, agent := range zzz.Agents() {
		if agent.Avatar == "" {
			t.Fatalf("agent %d has no avatar", agent.ID)
		}
		asset, ok := AvatarImage(agent.ID)
		if !ok {
			t.Fatalf("AvatarImage(%d) failed", agent.ID)
		}
		detail, list := syntheticCrops(asset)
		res := m.Match(detail, list)
		if res.AgentID != agent.ID {
			t.Fatalf("agent %d matched %d (score %.3f, second %.3f, margin %.3f): %s",
				agent.ID, res.AgentID, res.Score, res.Second, res.Margin, res.Evidence)
		}
		if res.Score < MinScore || res.Margin < MinMargin {
			t.Fatalf("agent %d synthetic score %.3f margin %.3f is below the accepted floor: %s",
				agent.ID, res.Score, res.Margin, res.Evidence)
		}
		if res.Score < minScore {
			minScore, minID = res.Score, agent.ID
		}
	}
	t.Logf("minimum legacy synthetic match score %.3f (agent %d)", minScore, minID)
}

// TestFixedGeometryMatchesAllDefaultsAndSkins verifies MatchWithOptions on
// calibrated 1080p Windows drive-storage geometry (44x44 detail with 31px
// disc, 46x46 card with 36.5px disc), including bright yellow-green
// selection-border corner contamination on the card crop and ±2.5px
// edge-column horizontal drift.
func TestFixedGeometryMatchesAllDefaultsAndSkins(t *testing.T) {
	m, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	opts := storageTestMatchOptions()

	minScore, minMargin := 1.0, 1.0
	minName := ""
	checked := 0
	for _, agent := range zzz.Agents() {
		names := append([]string{agent.Avatar}, zzz.AgentSkinAvatars(agent.ID)...)
		for i, name := range names {
			asset, ok := AssetImage(name)
			if !ok {
				t.Fatalf("AssetImage(%q) failed", name)
			}
			// Alternate edge-column horizontal shifts across portraits (-2.5, 0, +2.5).
			shiftX := float64((checked%3)-1) * 2.5
			detail, list := syntheticStorageCrops(asset, shiftX, true)
			res := m.MatchWithOptions(detail, list, opts)
			if res.AgentID != agent.ID {
				t.Fatalf("agent %d (%s, shiftX=%.1f) matched %d (score %.3f, detail %.3f, list %.3f, second %.3f, margin %.3f): %s",
					agent.ID, name, shiftX, res.AgentID, res.Score, res.DetailScore, res.ListScore, res.Second, res.Margin, res.Evidence)
			}
			if res.Template != name {
				// Same-AgentID byte-identical masked skins (such as
				// IconRoleCircle1641_01 and IconRoleCircle1641_02) tie on
				// score and deterministically pick the earlier template of
				// the same agent.
				if !sameAgentTemplate(agent, res.Template) {
					t.Fatalf("agent %d (%s) matched template %q from another agent", agent.ID, name, res.Template)
				}
			}
			if res.Score < MinScore || res.DetailScore < MinSideScore || res.ListScore < MinSideScore || res.Margin < MinMargin {
				t.Fatalf("agent %d (%s) score %.3f (%.3f/%.3f) margin %.3f below floor: %s",
					agent.ID, name, res.Score, res.DetailScore, res.ListScore, res.Margin, res.Evidence)
			}
			if res.Score < minScore {
				minScore, minName = res.Score, name
			}
			if res.Margin < minMargin {
				minMargin = res.Margin
			}
			// Verify legacy Match stays default-only and does not adopt skins
			// when IncludeSkins is false.
			if i > 0 {
				noSkins := opts
				noSkins.IncludeSkins = false
				if legacy := m.MatchWithOptions(detail, list, noSkins); legacy.Template == name {
					t.Fatalf("IncludeSkins=false matched skin template %s", name)
				}
			}
			checked++
		}
	}
	if checked != 94 {
		t.Fatalf("checked %d portraits, want 94", checked)
	}
	t.Logf("fixed-geometry 94-portrait check: min score %.3f (%s), min margin %.3f", minScore, minName, minMargin)
}

// TestFixedGeometrySelectionCornersBreakCircleBounds confirms that bright
// yellow-green selection borders entering the card crop corners do not hurt
// MatchWithOptions, whereas the half-and-half skin mismatch (detail has one
// skin, list has another skin of the same agent) is conservatively rejected.
func TestFixedGeometrySelectionCornersAndHalfSkinMismatch(t *testing.T) {
	m, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	opts := storageTestMatchOptions()

	skin1, ok := AssetImage("IconRoleCircle67_01")
	if !ok {
		t.Fatal("AssetImage(IconRoleCircle67_01) failed")
	}
	skin2, ok := AssetImage("IconRoleCircle67_02")
	if !ok {
		t.Fatal("AssetImage(IconRoleCircle67_02) failed")
	}

	detail1, list1 := syntheticStorageCrops(skin1, -2.5, true)
	res := m.MatchWithOptions(detail1, list1, opts)
	if res.AgentID != 1581 || res.Template != "IconRoleCircle67_01" {
		t.Fatalf("skin1 with selection corners matched %d (%s): %s", res.AgentID, res.Template, res.Evidence)
	}

	// Verify +4px vertical list shift (observed after bottom-row auto-scroll)
	// still matches cleanly within CenterTolY=4.
	detailShift, listShift := syntheticStorageCropsWithShift(skin1, -2.0, 4.0, true)
	resShift := m.MatchWithOptions(detailShift, listShift, opts)
	if resShift.AgentID != 1581 || resShift.Template != "IconRoleCircle67_01" {
		t.Fatalf("skin1 with +4px vertical shift matched %d (%s): %s", resShift.AgentID, resShift.Template, resShift.Evidence)
	}

	// Detail shows skin1, list shows skin2 of the SAME agent 1581: single-
	// template consistency must reject because no single template clears both
	// sides.
	_, list2 := syntheticStorageCrops(skin2, 0, true)
	mixed := m.MatchWithOptions(detail1, list2, opts)
	if mixed.AgentID != 0 {
		t.Fatalf("half-and-half same-agent skins matched %d (%s), want unknown: %s",
			mixed.AgentID, mixed.Template, mixed.Evidence)
	}
}

// TestDuplicateHandlingViaBuildMatcher exercises the real buildMatcher
// construction path for all three duplicate-portrait cases:
//  1. Two identical skins under the SAME AgentID are not flagged ambiguous.
//  2. Two identical portraits under DIFFERENT AgentIDs stay in the pool to
//     veto runner-ups and resolve to unknown ("identical") when matched.
//  3. A cross-ID collision on one skin does not taint another distinct skin
//     or default portrait of the same AgentID.
func TestDuplicateHandlingViaBuildMatcher(t *testing.T) {
	imgA, ok := AvatarImage(1011)
	if !ok {
		t.Fatal("AvatarImage(1011) failed")
	}
	imgB, ok := AvatarImage(1191)
	if !ok {
		t.Fatal("AvatarImage(1191) failed")
	}
	imgC, ok := AvatarImage(1311)
	if !ok {
		t.Fatal("AvatarImage(1311) failed")
	}

	// Convert imgA to RGBA and build a sibling whose outer corner (outside
	// MaskRadius) differs so we also verify that collision detection hashes
	// strictly the masked disc.
	imgARGBA := toRGBA(imgA)
	imgAOuterDiff := copyWithCornerTint(imgARGBA, color.RGBA{250, 10, 200, 255})

	t.Run("same-id duplicate skins stay matchable", func(t *testing.T) {
		m, err := buildMatcher([]templateSpec{
			{id: 1641, name: "def_1641", isSkin: false, img: imgB},
			{id: 1641, name: "skin_01", isSkin: true, img: imgARGBA},
			{id: 1641, name: "skin_02", isSkin: true, img: imgAOuterDiff},
			{id: 1311, name: "def_1311", isSkin: false, img: imgC},
		})
		if err != nil {
			t.Fatalf("buildMatcher: %v", err)
		}
		if len(m.crossIDPeers) != 0 {
			t.Fatalf("same-ID duplicate skins populated crossIDPeers: %v", m.crossIDPeers)
		}
		detail, list := syntheticStorageCrops(imgARGBA, 0, true)
		res := m.MatchWithOptions(detail, list, storageTestMatchOptions())
		if res.AgentID != 1641 {
			t.Fatalf("same-ID duplicate skins matched %d, want 1641: %s", res.AgentID, res.Evidence)
		}
	})

	t.Run("cross-id duplicate stays in pool and vetoes winner", func(t *testing.T) {
		m, err := buildMatcher([]templateSpec{
			{id: 1011, name: "def_1011", isSkin: false, img: imgARGBA},
			{id: 9999, name: "dup_9999", isSkin: false, img: imgAOuterDiff},
			{id: 1191, name: "def_1191", isSkin: false, img: imgB},
			{id: 1311, name: "def_1311", isSkin: false, img: imgC},
		})
		if err != nil {
			t.Fatalf("buildMatcher: %v", err)
		}
		if len(m.crossIDPeers) != 2 {
			t.Fatalf("crossIDPeers = %v, want 2 colliding indices", m.crossIDPeers)
		}
		detail, list := syntheticStorageCrops(imgARGBA, 0, false)
		res := m.MatchWithOptions(detail, list, storageTestMatchOptions())
		if res.AgentID != 0 || !strings.Contains(res.Evidence, "identical") {
			t.Fatalf("cross-ID duplicate matched %d (%s), want unknown with identical reason", res.AgentID, res.Evidence)
		}
		// Distinct non-colliding agent still matches cleanly.
		detailB, listB := syntheticStorageCrops(imgB, 0, false)
		resB := m.MatchWithOptions(detailB, listB, storageTestMatchOptions())
		if resB.AgentID != 1191 {
			t.Fatalf("non-colliding agent matched %d, want 1191: %s", resB.AgentID, resB.Evidence)
		}
	})

	t.Run("colliding skin does not taint unique skin of same agent", func(t *testing.T) {
		m, err := buildMatcher([]templateSpec{
			{id: 1011, name: "def_1011", isSkin: false, img: imgB},
			{id: 1011, name: "bad_skin_1011", isSkin: true, img: imgARGBA},
			{id: 9999, name: "dup_9999", isSkin: true, img: imgAOuterDiff},
			{id: 1311, name: "def_1311", isSkin: false, img: imgC},
		})
		if err != nil {
			t.Fatalf("buildMatcher: %v", err)
		}
		// Matching the colliding skin resolves to unknown.
		detailA, listA := syntheticStorageCrops(imgARGBA, 0, false)
		if res := m.MatchWithOptions(detailA, listA, storageTestMatchOptions()); res.AgentID != 0 || !strings.Contains(res.Evidence, "identical") {
			t.Fatalf("colliding skin matched %d (%s), want unknown with identical reason", res.AgentID, res.Evidence)
		}
		// Matching agent 1011's unique default portrait still succeeds.
		detailB, listB := syntheticStorageCrops(imgB, 0, false)
		if res := m.MatchWithOptions(detailB, listB, storageTestMatchOptions()); res.AgentID != 1011 {
			t.Fatalf("unique portrait of agent with one colliding skin matched %d, want 1011: %s", res.AgentID, res.Evidence)
		}
	})
}

// TestSyntheticAmbiguityStaysUnknown covers the two ways a guess could be
// tempting: two different avatars in the detail/list pair, and a flat
// portrait-like disc with no agent art.
func TestSyntheticAmbiguityStaysUnknown(t *testing.T) {
	m, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a, ok := AvatarImage(1011)
	if !ok {
		t.Fatal("AvatarImage(1011) failed")
	}
	b, ok := AvatarImage(1191)
	if !ok {
		t.Fatal("AvatarImage(1191) failed")
	}
	detail, _ := syntheticCrops(a)
	_, list := syntheticCrops(b)
	if res := m.Match(detail, list); res.AgentID != 0 {
		t.Fatalf("mixed avatars matched %d, want unknown: %s", res.AgentID, res.Evidence)
	}

	flatDetail := image.NewRGBA(image.Rect(0, 0, 44, 44))
	flatList := image.NewRGBA(image.Rect(0, 0, 32, 32))
	draw.Draw(flatDetail, flatDetail.Bounds(), &image.Uniform{C: color.RGBA{14, 13, 16, 255}}, image.Point{}, draw.Src)
	draw.Draw(flatList, flatList.Bounds(), &image.Uniform{C: color.RGBA{14, 13, 16, 255}}, image.Point{}, draw.Src)
	if res := m.Match(flatDetail, flatList); res.AgentID != 0 {
		t.Fatalf("flat crops matched %d, want unknown: %s", res.AgentID, res.Evidence)
	}
	flatList46 := image.NewRGBA(image.Rect(0, 0, 46, 46))
	draw.Draw(flatList46, flatList46.Bounds(), &image.Uniform{C: color.RGBA{14, 13, 16, 255}}, image.Point{}, draw.Src)
	if res := m.MatchWithOptions(flatDetail, flatList46, storageTestMatchOptions()); res.AgentID != 0 {
		t.Fatalf("flat fixed-geometry crops matched %d, want unknown: %s", res.AgentID, res.Evidence)
	}
}

// TestRealFrameIdentityStaysUnknown pins the feasibility result on the
// legacy macOS cloud-client sample (s2-70-unlocked-equipped/frame-0001.png,
// Yixuan 1371 in an alternate outfit whose list crop is clipped): legacy
// Match stays unknown with low score.
func TestRealFrameIdentityStaysUnknown(t *testing.T) {
	detail := loadPNG(t, filepath.Join("testdata", "s2-70-detail-avatar.png"))
	list := loadPNG(t, filepath.Join("testdata", "s2-70-list-avatar.png"))
	if detail.Bounds().Size() != image.Pt(44, 44) || list.Bounds().Size() != image.Pt(32, 32) {
		t.Fatalf("real crops are %v/%v, want 44x44 and 32x32", detail.Bounds().Size(), list.Bounds().Size())
	}
	res := Match(detail, list)
	if res.AgentID != 0 {
		t.Fatalf("real frame matched %d, want unknown: %s", res.AgentID, res.Evidence)
	}
	if res.Score >= MinScore {
		t.Fatalf("real frame score %.3f reached the acceptance floor %.3f: %s", res.Score, MinScore, res.Evidence)
	}
	if res.Score >= 0.6 {
		t.Fatalf("real frame score %.3f is unexpectedly high; re-check the feasibility conclusion: %s", res.Score, res.Evidence)
	}
	if !strings.Contains(res.Evidence, "unavailable") {
		t.Fatalf("real frame evidence does not report the unknown: %s", res.Evidence)
	}
}

func sameAgentTemplate(agent zzz.Agent, name string) bool {
	if agent.Avatar == name {
		return true
	}
	for _, s := range zzz.AgentSkinAvatars(agent.ID) {
		if s == name {
			return true
		}
	}
	return false
}

// TestCoarseToFineMatchesExhaustive verifies that whenever scoreWindows
// accepts a non-zero AgentID, the entire Result (winner, scores, runner-up,
// margin, and evidence) is bit-for-bit identical to full exhaustive scoring
// across all active templates.
func TestCoarseToFineMatchesExhaustive(t *testing.T) {
	m, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	opts := storageTestMatchOptions()
	allActive := make([]int, len(m.assets))
	for i := range m.assets {
		allActive[i] = i
	}
	for i, agent := range zzz.Agents() {
		if i%4 != 0 {
			continue
		}
		names := append([]string{agent.Avatar}, zzz.AgentSkinAvatars(agent.ID)...)
		for _, name := range names {
			img, ok := AssetImage(name)
			if !ok {
				t.Fatalf("AssetImage(%q) failed", name)
			}
			detail, list := syntheticStorageCrops(img, -2.5, true)
			dWins, relD := fixedCropWindows(detail, opts.Detail)
			lWins, relL := fixedCropWindows(list, opts.List)
			got := m.scoreWindows(dWins, lWins, true, false, FixedMinScore, FixedMinSideScore)
			want := m.scoreCandidates(allActive, dWins, lWins, true, false, FixedMinScore, FixedMinSideScore)
			relD()
			relL()
			if got != want {
				t.Fatalf("%s scoreWindows=%+v != exhaustive=%+v", name, got, want)
			}
		}
	}
}

// TestAcceptPathExhaustiveVetoRejectsCoarseMissedCompetitor constructs a
// window bank where a non-shortlisted competitor scores low on every coarse
// window yet peaks on a fine-only window closely enough to shrink the
// cross-ID margin below MinMargin. Coarse-only scoring would wrongly accept;
// scoreWindows must catch the competitor on the accept path and reject.
func TestAcceptPathExhaustiveVetoRejectsCoarseMissedCompetitor(t *testing.T) {
	vecLen := 4 * len(maskPoints)
	n := len(maskPoints)
	unitVec := func(seed int) []float32 {
		v := make([]float32, vecLen)
		for c := 0; c < 4; c++ {
			out := v[c*n : (c+1)*n]
			var sum float64
			for k := 0; k < n; k++ {
				val := math.Sin(float64((k+1)*(seed+3)+c*17)) + 0.5*math.Cos(float64((k+1)*(seed*2+1)))
				out[k] = float32(val)
				sum += val
			}
			mean := sum / float64(n)
			var sq float64
			for k := 0; k < n; k++ {
				d := float64(out[k]) - mean
				out[k] = float32(d)
				sq += d * d
			}
			inv := float32(1.0 / math.Sqrt(sq))
			for k := 0; k < n; k++ {
				out[k] *= inv
			}
		}
		return v
	}

	// Build 25 distinct agents: agent 1001 matches the coarse+fine window
	// cleanly; agent 2000 (index 24) is orthogonal/negative on the coarse
	// window so it misses top-16, but matches a fine-only window at ~0.95
	// (shrinking margin well below 0.08).
	winner := unitVec(1)
	sneaky := unitVec(99)
	negWinner := make([]float32, vecLen)
	for i := range winner {
		negWinner[i] = -winner[i]
	}

	m := &Matcher{
		assets:             make([]asset, 0, 25),
		crossIDPeers:       make(map[int][]int),
		legacyCrossIDPeers: make(map[int][]int),
	}
	m.assets = append(m.assets, asset{id: 1001, name: "winner", packed: winner})
	for i := 1; i <= 23; i++ {
		// Mildly correlated with winner on coarse so all 23 outrank sneaky
		// (which is aligned to -winner on coarse) and push sneaky out of top-16.
		base := unitVec(i + 10)
		v := make([]float32, vecLen)
		for c := 0; c < 4; c++ {
			var sq float64
			for k := 0; k < n; k++ {
				idx := c*n + k
				val := float64(0.35*winner[idx] + 0.65*base[idx])
				v[idx] = float32(val)
				sq += val * val
			}
			inv := float32(1.0 / math.Sqrt(sq))
			for k := 0; k < n; k++ {
				v[c*n+k] *= inv
			}
		}
		m.assets = append(m.assets, asset{id: 1001 + i, name: "filler", packed: v})
	}
	m.assets = append(m.assets, asset{id: 2000, name: "sneaky_veto", packed: sneaky})

	// Build 28 windows (> 27 so coarse pruning triggers): 1 coarse window
	// matching winner, 26 fine filler windows matching winner, and 1 fine-only
	// window matching sneaky (score ~0.95).
	blendSneaky := make([]float32, vecLen)
	for c := 0; c < 4; c++ {
		var sq float64
		for k := 0; k < n; k++ {
			idx := c*n + k
			val := float64(0.96*sneaky[idx] + 0.28*winner[idx])
			blendSneaky[idx] = float32(val)
			sq += val * val
		}
		inv := float32(1.0 / math.Sqrt(sq))
		for k := 0; k < n; k++ {
			blendSneaky[c*n+k] *= inv
		}
	}
	wins := make([]windowVec, 0, 28)
	wins = append(wins, windowVec{packed: winner, coarse: true})
	for i := 0; i < 26; i++ {
		wins = append(wins, windowVec{packed: winner, coarse: false})
	}
	wins = append(wins, windowVec{packed: blendSneaky, coarse: false})

	active := make([]int, len(m.assets))
	for i := range active {
		active[i] = i
	}
	shortlist := m.selectCandidates(active, wins, wins, true, false)
	for _, idx := range shortlist {
		if m.assets[idx].id == 2000 {
			t.Fatal("test setup failed: sneaky competitor unexpectedly entered coarse shortlist")
		}
	}
	// Coarse-only shortlist would wrongly accept agent 1001.
	coarseOnly := m.scoreCandidates(shortlist, wins, wins, true, false, FixedMinScore, FixedMinSideScore)
	if coarseOnly.AgentID != 1001 {
		t.Fatalf("coarse-only setup = %+v, want acceptance of 1001", coarseOnly)
	}
	// Full scoreWindows must run exhaustive veto and reject (margin < 0.08).
	got := m.scoreWindows(wins, wins, true, false, FixedMinScore, FixedMinSideScore)
	want := m.scoreCandidates(active, wins, wins, true, false, FixedMinScore, FixedMinSideScore)
	if got.AgentID != 0 {
		t.Fatalf("scoreWindows accepted %d despite fine-only competitor, want 0: %+v", got.AgentID, got)
	}
	if got != want {
		t.Fatalf("scoreWindows=%+v != exhaustive=%+v", got, want)
	}
}

// TestLegacyMatchUsesCatmullRomTemplates verifies that legacy Match keeps
// CatmullRom default templates isolated from fixed-geometry BiLinear
// templates so legacy scores and verdicts remain unchanged.
func TestLegacyMatchUsesCatmullRomTemplates(t *testing.T) {
	m, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	detail := loadPNG(t, filepath.Join("testdata", "s2-70-detail-avatar.png"))
	list := loadPNG(t, filepath.Join("testdata", "s2-70-list-avatar.png"))
	dWins, ok := legacyCropWindows(detail)
	if !ok {
		t.Fatal("legacyCropWindows(detail) failed")
	}
	lWins, ok := legacyCropWindows(list)
	if !ok {
		t.Fatal("legacyCropWindows(list) failed")
	}
	got := m.Match(detail, list)
	wantLegacy := m.scoreWindows(dWins, lWins, false, true, MinScore, MinSideScore)
	if got != wantLegacy {
		t.Fatalf("Match = %+v, want CatmullRom legacy result %+v", got, wantLegacy)
	}
	// Verify every default asset carries a distinct CatmullRom vector.
	differ := 0
	for _, a := range m.assets {
		if a.isSkin {
			if len(a.legacyPacked) != 0 {
				t.Fatalf("skin %s unexpectedly populated legacyPacked", a.name)
			}
			continue
		}
		if len(a.legacyPacked) != len(a.packed) {
			t.Fatalf("default %s legacyPacked len = %d, want %d", a.name, len(a.legacyPacked), len(a.packed))
		}
		for i := range a.packed {
			if a.packed[i] != a.legacyPacked[i] {
				differ++
				break
			}
		}
	}
	if differ != m.defaultCount {
		t.Fatalf("%d/%d defaults differed between BiLinear and CatmullRom", differ, m.defaultCount)
	}
}

func BenchmarkMatchWithOptions(b *testing.B) {
	m, err := New()
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	skin, ok := AssetImage("IconRoleCircle67_01")
	if !ok {
		b.Fatal("AssetImage(IconRoleCircle67_01) failed")
	}
	detail, list := syntheticStorageCrops(skin, -2.5, true)
	opts := storageTestMatchOptions()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := m.MatchWithOptions(detail, list, opts)
		if res.AgentID != 1581 {
			b.Fatalf("got %d, want 1581", res.AgentID)
		}
	}
}

func BenchmarkMatchWithOptionsReject(b *testing.B) {
	m, err := New()
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	a, ok := AvatarImage(1011)
	if !ok {
		b.Fatal("AvatarImage(1011) failed")
	}
	other, ok := AvatarImage(1191)
	if !ok {
		b.Fatal("AvatarImage(1191) failed")
	}
	detail, _ := syntheticStorageCrops(a, 0, true)
	_, list := syntheticStorageCrops(other, 0, true)
	opts := storageTestMatchOptions()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := m.MatchWithOptions(detail, list, opts)
		if res.AgentID != 0 {
			b.Fatalf("got %d, want 0", res.AgentID)
		}
	}
}

func storageTestMatchOptions() MatchOptions {
	return MatchOptions{
		Detail: CropGeometry{
			CenterX:     21.5,
			CenterY:     21.5,
			Diameter:    31.0,
			CenterTolX:  2,
			CenterTolY:  2,
			DiameterTol: 2,
		},
		List: CropGeometry{
			CenterX:     23.0,
			CenterY:     23.0,
			Diameter:    36.5,
			CenterTolX:  3,
			CenterTolY:  4,
			DiameterTol: 2,
		},
		IncludeSkins: true,
	}
}

// syntheticStorageCrops renders one embedded portrait into calibrated 1080p
// Windows drive-storage crop geometry (44x44 detail with 31px disc at
// (21.5,21.5); 46x46 list with 36.5px disc at (23+shiftX, 23)), optionally
// painting bright yellow-green selection-border pixels into the list crop's
// top-right/bottom-right corners as observed on selected cards.
func syntheticStorageCrops(asset image.Image, listShiftX float64, withSelectionCorners bool) (*image.RGBA, *image.RGBA) {
	return syntheticStorageCropsWithShift(asset, listShiftX, 0, withSelectionCorners)
}

func syntheticStorageCropsWithShift(asset image.Image, listShiftX, listShiftY float64, withSelectionCorners bool) (*image.RGBA, *image.RGBA) {
	detail := image.NewRGBA(image.Rect(0, 0, 44, 44))
	list := image.NewRGBA(image.Rect(0, 0, 46, 46))
	draw.Draw(detail, detail.Bounds(), &image.Uniform{C: color.RGBA{14, 13, 16, 255}}, image.Point{}, draw.Src)
	draw.Draw(list, list.Bounds(), &image.Uniform{C: color.RGBA{14, 13, 16, 255}}, image.Point{}, draw.Src)

	if withSelectionCorners {
		sel := color.RGBA{225, 250, 20, 255}
		for y := 0; y < 10; y++ {
			for x := 36; x < 46; x++ {
				list.SetRGBA(x, y, sel)
			}
		}
		for y := 0; y < 46; y++ {
			for x := 43; x < 46; x++ {
				list.SetRGBA(x, y, sel)
			}
		}
	}

	// Detail colored disc: 31x31 centered at (21.5, 21.5) -> [6, 37).
	xdraw.CatmullRom.Scale(detail, image.Rect(6, 6, 37, 37), asset, asset.Bounds(), xdraw.Over, nil)
	// List colored disc: ~36-37px centered at (23 + listShiftX, 23 + listShiftY).
	lx0 := int(23.0 + listShiftX - 18.0 + 0.5)
	ly0 := int(23.0 + listShiftY - 18.0 + 0.5)
	xdraw.CatmullRom.Scale(list, image.Rect(lx0, ly0, lx0+36, ly0+36), asset, asset.Bounds(), xdraw.Over, nil)

	degrade(detail)
	degrade(list)
	return detail, list
}

func copyWithCornerTint(src image.Image, c color.RGBA) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	xdraw.Copy(dst, image.Point{}, src, b, xdraw.Src, nil)
	for y := 0; y < 6; y++ {
		for x := 0; x < 6; x++ {
			dst.SetRGBA(x, y, c)
		}
	}
	return dst
}

// syntheticCrops builds the legacy detail/list crop geometry around one
// embedded avatar and degrades it deterministically. The detail crop is
// 44x44 with the avatar at (3,4)-(36,37); the list crop is 32x32 with the
// avatar at (1,1)-(31,31).
func syntheticCrops(asset image.Image) (*image.RGBA, *image.RGBA) {
	detail := image.NewRGBA(image.Rect(0, 0, 44, 44))
	list := image.NewRGBA(image.Rect(0, 0, 32, 32))
	draw.Draw(detail, detail.Bounds(), &image.Uniform{C: color.RGBA{14, 13, 16, 255}}, image.Point{}, draw.Src)
	draw.Draw(list, list.Bounds(), &image.Uniform{C: color.RGBA{14, 13, 16, 255}}, image.Point{}, draw.Src)
	xdraw.CatmullRom.Scale(detail, image.Rect(3, 4, 36, 37), asset, asset.Bounds(), xdraw.Over, nil)
	xdraw.CatmullRom.Scale(list, image.Rect(1, 1, 31, 31), asset, asset.Bounds(), xdraw.Over, nil)
	degrade(detail)
	degrade(list)
	return detail, list
}

// degrade adds deterministic ±3 RGB noise so the synthetic pair resembles
// a quantized stream frame rather than a lossless copy.
func degrade(img *image.RGBA) {
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < img.Bounds().Dx(); x++ {
			i := img.PixOffset(x, y)
			n := (x*31+y*17+7)%7 - 3
			for c := 0; c < 3; c++ {
				img.Pix[i+c] = uint8(clamp(int(img.Pix[i+c]) + n))
			}
		}
	}
}

func loadPNG(t *testing.T, path string) image.Image {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return img
}

func clamp(v int) int {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}
