// Package agentavatars identifies the equipper of a drive disc from the
// game's circular agent avatars. All 65 Nanoka 3.4 catalog agents carry an
// embedded default IconRoleCircle image, plus 29 alternate-outfit (skin)
// circular portraits (94 embedded WebP assets total: 27 from Nanoka 3.4 and
// 1601_01/1661_01 from Enka Network), so matching never touches the network.
//
// The matcher is deliberately conservative. It scores each candidate
// template against both the detail-pane avatar (primary evidence) and the
// list cell's top-right avatar (confirmation), aggregates per fairy
// AgentID by taking that agent's best single-template combined score, and
// accepts only a clear top-1 AgentID with a margin over the runner-up
// distinct AgentID. If two templates belonging to different agents ever
// normalize to identical masked pixels, both remain in the scoring pool to
// veto false winners and resolve to unknown when they win.
//
// Legacy Match(detail, list) keeps default-only portraits and crop-wide
// circleBounds alignment for backward compatibility with older pages.
// MatchWithOptions accepts calibrated fixed-geometry disc coordinates and
// enables skin templates for the 1080p Windows drive-storage page.
package agentavatars

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"fmt"
	"image"
	"math"
	"sort"
	"sync"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/webp"

	"github.com/LoTwT/youkai/internal/game/zzz"
)

//go:embed assets/*.webp
var embedded embed.FS

// Matching normalization and acceptance thresholds. Both avatars are
// sampled on a 32x32 grid restricted to a circular mask of radius 13,
// excluding the game's outer border and transparent corners.
const (
	// MatchSize is the square grid both avatars and every embedded template
	// are normalized to.
	MatchSize = 32
	// MaskRadius is the radius of the compared disc inside MatchSize.
	MaskRadius = 13.0
	// MinScore is the lowest combined detail/list correlation accepted as
	// a reliable identity in legacy circleBounds Match mode.
	MinScore = 0.90
	// MinMargin is the required gap between the best AgentID and the
	// runner-up distinct AgentID in both legacy and fixed-geometry modes.
	MinMargin = 0.08
	// MinSideScore requires both the detail and the list avatar to carry
	// their own evidence in legacy circleBounds Match mode.
	MinSideScore = 0.88
	// FixedMinScore and FixedMinSideScore are the calibrated acceptance
	// thresholds for fixed-geometry MatchWithOptions on Windows 1080p
	// drive-storage crops (grounded in 1,040-disc live audit: 92x92
	// cross-ID ceiling 0.799, unknown-skin ceiling 0.697/0.711, live
	// known-template floor 0.875/0.844).
	FixedMinScore     = 0.86
	FixedMinSideScore = 0.82
	// alignRadius is the integer pixel search around the detected circle in
	// legacy circleBounds mode.
	alignRadius = 1
	// assetDir is the embedded resource directory.
	assetDir = "assets"
	// assetSize is the native size of every IconRoleCircle image.
	assetSize = 142
	// maxFixedTol caps caller-supplied fixed-geometry search radii so a bad
	// call cannot trigger an unbounded window sweep.
	maxFixedTol = 6
)

// maskPoints holds the (x, y) pixel coordinates inside MaskRadius on the
// MatchSize x MatchSize grid, plus normalized [-1, 1] disc offsets for
// direct bilinear sampling.
var (
	maskPoints []image.Point
	maskNormX  []float64
	maskNormY  []float64
)

func init() {
	for y := 0; y < MatchSize; y++ {
		ny := (float64(y) + 0.5 - float64(MatchSize)/2) / (float64(MatchSize) / 2)
		for x := 0; x < MatchSize; x++ {
			if !maskPixel(x, y) {
				continue
			}
			nx := (float64(x) + 0.5 - float64(MatchSize)/2) / (float64(MatchSize) / 2)
			maskPoints = append(maskPoints, image.Pt(x, y))
			maskNormX = append(maskNormX, nx)
			maskNormY = append(maskNormY, ny)
		}
	}
}

// CropGeometry describes the calibrated colored portrait disc inside one
// avatar crop, in crop-local pixel coordinates relative to the crop's
// top-left corner, together with bounded search tolerances.
type CropGeometry struct {
	CenterX     float64
	CenterY     float64
	Diameter    float64
	CenterTolX  int
	CenterTolY  int
	DiameterTol int
}

// valid reports whether g specifies a usable positive portrait disc.
func (g CropGeometry) valid() bool {
	return g.Diameter >= 8 &&
		g.CenterTolX >= 0 && g.CenterTolX <= maxFixedTol &&
		g.CenterTolY >= 0 && g.CenterTolY <= maxFixedTol &&
		g.DiameterTol >= 0 && g.DiameterTol <= maxFixedTol
}

// MatchOptions configures fixed-geometry disc matching and skin-template
// participation. Both Detail and List geometries must be valid.
type MatchOptions struct {
	Detail       CropGeometry
	List         CropGeometry
	IncludeSkins bool
}

// Result is one deterministic identity verdict. AgentID is 0 whenever the
// evidence is absent, ambiguous or below threshold; callers must write a
// null agentId in that case and never substitute a runner-up.
type Result struct {
	AgentID     int
	Template    string
	Score       float64
	DetailScore float64
	ListScore   float64
	Second      float64
	Margin      float64
	Evidence    string
}

// Matcher holds the normalized embedded templates. It is immutable after
// construction and safe for concurrent use.
type Matcher struct {
	assets       []asset
	defaultCount int
	// crossIDPeers maps a template index to indices of other templates that
	// share identical BiLinear masked pixels under a different AgentID (for
	// fixed-geometry MatchWithOptions). legacyCrossIDPeers indexes the same
	// relation over CatmullRom default portraits for legacy Match.
	// Same-AgentID duplicate skins are intentionally excluded.
	crossIDPeers       map[int][]int
	legacyCrossIDPeers map[int][]int
}

// templateSpec describes one raw portrait image to normalize into a Matcher.
type templateSpec struct {
	id     int
	name   string
	isSkin bool
	img    image.Image
}

// asset is one embedded template reduced to four zero-mean, unit-L2-norm
// masked channel vectors (gray, R, G, B) packed contiguously into packed
// (length 4*len(maskPoints)). Any flat/invalid channel is zero-filled so
// exact 4-channel mean NCC is a single branchless dot product divided by 4.
// Default portraits also retain legacyPacked normalized with CatmullRom so
// legacy Match preserves its original scores and verdicts.
type asset struct {
	id           int
	name         string
	isSkin       bool
	packed       []float32
	legacyPacked []float32
	sig          [32]byte
	legacySig    [32]byte
}

// windowVec is one precomputed candidate crop window (either a ±1 legacy
// shift or one fixed-geometry (cx, cy, diameter) sample) packed in the same
// 4*len(maskPoints) contiguous layout as asset.packed.
type windowVec struct {
	packed []float32
	coarse bool
}

type scoredTemplate struct {
	idx      int
	id       int
	name     string
	detail   float64
	list     float64
	combined float64
}

// New loads and normalizes every embedded default and skin avatar. It fails
// when a catalog default or listed skin file is missing, unreadable, or has
// the wrong dimensions, because that would make the matcher silently
// incomplete.
func New() (*Matcher, error) {
	agents := zzz.Agents()
	specs := make([]templateSpec, 0, len(agents))
	defaultCount := 0
	for _, agent := range agents {
		if agent.Avatar == "" {
			return nil, fmt.Errorf("agentavatars: agent %d (%s) has no default avatar", agent.ID, agent.Name)
		}
		img, err := decodeEmbedded(agent.Avatar, agent.ID)
		if err != nil {
			return nil, err
		}
		specs = append(specs, templateSpec{id: agent.ID, name: agent.Avatar, img: img})
		defaultCount++
		for _, skin := range zzz.AgentSkinAvatars(agent.ID) {
			skinImg, err := decodeEmbedded(skin, agent.ID)
			if err != nil {
				return nil, err
			}
			specs = append(specs, templateSpec{id: agent.ID, name: skin, isSkin: true, img: skinImg})
		}
	}
	if defaultCount != len(agents) {
		return nil, fmt.Errorf("agentavatars: %d default avatars, want %d", defaultCount, len(agents))
	}
	return buildMatcher(specs)
}

func decodeEmbedded(name string, agentID int) (image.Image, error) {
	data, err := embedded.ReadFile(assetDir + "/" + name + ".webp")
	if err != nil {
		return nil, fmt.Errorf("agentavatars: read %s for agent %d: %w", name, agentID, err)
	}
	src, err := webp.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("agentavatars: decode %s for agent %d: %w", name, agentID, err)
	}
	if src.Bounds().Dx() != assetSize || src.Bounds().Dy() != assetSize {
		return nil, fmt.Errorf("agentavatars: %s is %v, want %dx%d", name, src.Bounds(), assetSize, assetSize)
	}
	return src, nil
}

// buildMatcher normalizes a slice of portrait templates and indexes any
// cross-AgentID masked-pixel collisions. Colliding templates stay in
// m.assets so they continue participating in scoring and can veto false
// winners.
func buildMatcher(specs []templateSpec) (*Matcher, error) {
	m := &Matcher{
		assets:             make([]asset, 0, len(specs)),
		crossIDPeers:       make(map[int][]int),
		legacyCrossIDPeers: make(map[int][]int),
	}
	bySig := make(map[[32]byte][]int, len(specs))
	byLegacySig := make(map[[32]byte][]int, len(specs))
	for _, spec := range specs {
		a, err := normalizeAsset(spec.id, spec.name, spec.isSkin, spec.img)
		if err != nil {
			return nil, err
		}
		idx := len(m.assets)
		m.assets = append(m.assets, a)
		bySig[a.sig] = append(bySig[a.sig], idx)
		if !spec.isSkin {
			m.defaultCount++
			byLegacySig[a.legacySig] = append(byLegacySig[a.legacySig], idx)
		}
	}
	indexCrossIDPeers(m.assets, bySig, m.crossIDPeers)
	indexCrossIDPeers(m.assets, byLegacySig, m.legacyCrossIDPeers)
	return m, nil
}

func indexCrossIDPeers(assets []asset, bySig map[[32]byte][]int, dst map[int][]int) {
	for _, group := range bySig {
		if len(group) < 2 {
			continue
		}
		for _, i := range group {
			for _, j := range group {
				if i != j && assets[i].id != assets[j].id {
					dst[i] = append(dst[i], j)
				}
			}
		}
	}
}

// Match identifies the equipper from the detail and list avatar crops using
// legacy default-portrait-only matching and crop-wide circleBounds
// alignment. Both crops are required.
func (m *Matcher) Match(detail, list image.Image) Result {
	if m == nil || len(m.assets) == 0 {
		return Result{Evidence: "agent avatar match unavailable: the matcher carries no assets"}
	}
	detailWins, ok := legacyCropWindows(detail)
	if !ok {
		return Result{Evidence: "agent avatar match unavailable: the detail avatar crop is unusable"}
	}
	listWins, ok := legacyCropWindows(list)
	if !ok {
		return Result{Evidence: "agent avatar match unavailable: the list avatar crop is unusable"}
	}
	return m.scoreWindows(detailWins, listWins, false, true, MinScore, MinSideScore)
}

// MatchWithOptions identifies the equipper using calibrated crop-local disc
// geometries and optional skin templates. Unlike legacy Match, it evaluates
// bounded fixed-geometry windows directly on the crops without crop-wide
// circleBounds detection or a secondary ±1 post-normalization search.
func (m *Matcher) MatchWithOptions(detail, list image.Image, opts MatchOptions) Result {
	if m == nil || len(m.assets) == 0 {
		return Result{Evidence: "agent avatar match unavailable: the matcher carries no assets"}
	}
	if !opts.Detail.valid() {
		return Result{Evidence: "agent avatar match unavailable: invalid detail avatar geometry"}
	}
	if !opts.List.valid() {
		return Result{Evidence: "agent avatar match unavailable: invalid list avatar geometry"}
	}
	detailRGBA := toRGBA(detail)
	if detailRGBA == nil {
		return Result{Evidence: "agent avatar match unavailable: the detail avatar crop is unusable"}
	}
	listRGBA := toRGBA(list)
	if listRGBA == nil {
		return Result{Evidence: "agent avatar match unavailable: the list avatar crop is unusable"}
	}
	detailWins, releaseDetail := fixedCropWindows(detailRGBA, opts.Detail)
	if releaseDetail != nil {
		defer releaseDetail()
	}
	if len(detailWins) == 0 {
		return Result{Evidence: "agent avatar match unavailable: the detail avatar crop is unusable"}
	}
	listWins, releaseList := fixedCropWindows(listRGBA, opts.List)
	if releaseList != nil {
		defer releaseList()
	}
	if len(listWins) == 0 {
		return Result{Evidence: "agent avatar match unavailable: the list avatar crop is unusable"}
	}
	return m.scoreWindows(detailWins, listWins, opts.IncludeSkins, false, FixedMinScore, FixedMinSideScore)
}

type scoreAccumulator struct {
	detailBestID    int
	detailBestScore float64
	listBestID      int
	listBestScore   float64
	bestByID        map[int]scoredTemplate
}

func newScoreAccumulator(capacity int) *scoreAccumulator {
	return &scoreAccumulator{
		detailBestScore: -2.0,
		listBestScore:   -2.0,
		bestByID:        make(map[int]scoredTemplate, capacity),
	}
}

func (m *Matcher) scoreWindows(detailWins, listWins []windowVec, includeSkins, legacy bool, minScore, minSideScore float64) Result {
	active := make([]int, 0, len(m.assets))
	for i := range m.assets {
		if !includeSkins && m.assets[i].isSkin {
			continue
		}
		active = append(active, i)
	}
	if len(active) == 0 {
		return Result{Evidence: "agent avatar match unavailable: no active templates"}
	}

	candidates := m.selectCandidates(active, detailWins, listWins, includeSkins, legacy)
	acc := newScoreAccumulator(len(active))
	m.accumulateScores(acc, candidates, detailWins, listWins, legacy)
	res := m.finalizeScore(acc, includeSkins, legacy, minScore, minSideScore)

	// Fast coarse rejection is safe, but before emitting any non-zero AgentID
	// evaluate all remaining active templates on the full fine grid so a
	// non-shortlisted competitor peaking at a skipped offset can still flip
	// side-best agreement or shrink the cross-ID margin below MinMargin.
	if res.AgentID != 0 && len(candidates) < len(active) {
		scored := make(map[int]bool, len(candidates))
		for _, idx := range candidates {
			scored[idx] = true
		}
		remaining := make([]int, 0, len(active)-len(candidates))
		for _, idx := range active {
			if !scored[idx] {
				remaining = append(remaining, idx)
			}
		}
		m.accumulateScores(acc, remaining, detailWins, listWins, legacy)
		res = m.finalizeScore(acc, includeSkins, legacy, minScore, minSideScore)
	}
	return res
}

// selectCandidates narrows large fixed-geometry window banks via a coarse
// pass over stride-2 windows before running the full fine grid on the
// finalists. Small window banks (such as legacy 9-window Match) skip
// pruning and evaluate every active template directly.
func (m *Matcher) selectCandidates(active []int, detailWins, listWins []windowVec, includeSkins, legacy bool) []int {
	const shortlistK = 16
	if len(active) <= shortlistK || (len(detailWins) <= 27 && len(listWins) <= 27) {
		return active
	}
	coarseDetail := filterCoarse(detailWins)
	coarseList := filterCoarse(listWins)
	if len(coarseDetail) == 0 || len(coarseList) == 0 {
		return active
	}

	type coarseScore struct {
		idx      int
		detail   float64
		list     float64
		combined float64
	}
	scores := make([]coarseScore, len(active))
	for i, idx := range active {
		a := &m.assets[idx]
		ds := a.bestScore(coarseDetail, legacy)
		ls := a.bestScore(coarseList, legacy)
		scores[i] = coarseScore{idx: idx, detail: ds, list: ls, combined: (ds + ls) / 2}
	}

	peerMap := m.crossIDPeers
	if legacy {
		peerMap = m.legacyCrossIDPeers
	}
	picked := make(map[int]bool, shortlistK*3)
	addTop := func(less func(i, j int) bool) {
		sort.Slice(scores, less)
		limit := minInt(shortlistK, len(scores))
		for i := 0; i < limit; i++ {
			idx := scores[i].idx
			picked[idx] = true
			for _, peer := range peerMap[idx] {
				if includeSkins || !m.assets[peer].isSkin {
					picked[peer] = true
				}
			}
		}
	}
	addTop(func(i, j int) bool { return scores[i].combined > scores[j].combined })
	addTop(func(i, j int) bool { return scores[i].detail > scores[j].detail })
	addTop(func(i, j int) bool { return scores[i].list > scores[j].list })

	finalists := make([]int, 0, len(picked))
	for _, idx := range active {
		if picked[idx] {
			finalists = append(finalists, idx)
		}
	}
	return finalists
}

func filterCoarse(wins []windowVec) []windowVec {
	out := make([]windowVec, 0, 24)
	for _, w := range wins {
		if w.coarse {
			out = append(out, w)
		}
	}
	return out
}

func (m *Matcher) scoreCandidates(candidates []int, detailWins, listWins []windowVec, includeSkins, legacy bool, minScore, minSideScore float64) Result {
	acc := newScoreAccumulator(len(candidates))
	m.accumulateScores(acc, candidates, detailWins, listWins, legacy)
	return m.finalizeScore(acc, includeSkins, legacy, minScore, minSideScore)
}

func (m *Matcher) accumulateScores(acc *scoreAccumulator, candidates []int, detailWins, listWins []windowVec, legacy bool) {
	for _, idx := range candidates {
		a := &m.assets[idx]
		ds := a.bestScore(detailWins, legacy)
		ls := a.bestScore(listWins, legacy)
		st := scoredTemplate{
			idx:      idx,
			id:       a.id,
			name:     a.name,
			detail:   ds,
			list:     ls,
			combined: (ds + ls) / 2,
		}
		if ds > acc.detailBestScore || (ds == acc.detailBestScore && a.id < acc.detailBestID) {
			acc.detailBestScore, acc.detailBestID = ds, a.id
		}
		if ls > acc.listBestScore || (ls == acc.listBestScore && a.id < acc.listBestID) {
			acc.listBestScore, acc.listBestID = ls, a.id
		}
		if prev, ok := acc.bestByID[a.id]; !ok || st.combined > prev.combined || (st.combined == prev.combined && st.idx < prev.idx) {
			acc.bestByID[a.id] = st
		}
	}
}

func (m *Matcher) finalizeScore(acc *scoreAccumulator, includeSkins, legacy bool, minScore, minSideScore float64) Result {
	ranked := make([]scoredTemplate, 0, len(acc.bestByID))
	for _, st := range acc.bestByID {
		ranked = append(ranked, st)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].combined != ranked[j].combined {
			return ranked[i].combined > ranked[j].combined
		}
		return ranked[i].id < ranked[j].id
	})

	top := ranked[0]
	var second scoredTemplate
	if len(ranked) > 1 {
		second = ranked[1]
	}
	res := Result{
		Template:    top.name,
		Score:       top.combined,
		DetailScore: top.detail,
		ListScore:   top.list,
		Second:      second.combined,
		Margin:      top.combined - second.combined,
	}

	if peerID, ambiguous := m.activeCrossIDCollision(top.idx, includeSkins, legacy); ambiguous {
		res.Evidence = fmt.Sprintf(
			"agent avatar match unavailable: agents %d and %d embed identical portraits (template %s, score %.3f), so the identity is ambiguous",
			top.id, peerID, top.name, top.combined)
		return res
	}

	reason := ""
	switch {
	case top.combined < minScore:
		reason = fmt.Sprintf("the best candidate %d (%s) scores %.3f < %.3f", top.id, top.name, top.combined, minScore)
	case top.detail < minSideScore || top.list < minSideScore:
		reason = fmt.Sprintf("candidate %d (%s) detail/list scores %.3f/%.3f are below %.3f",
			top.id, top.name, top.detail, top.list, minSideScore)
	case acc.detailBestID != top.id || acc.listBestID != top.id:
		reason = fmt.Sprintf("the detail avatar prefers %d and the list avatar prefers %d", acc.detailBestID, acc.listBestID)
	case len(ranked) > 1 && res.Margin < MinMargin:
		reason = fmt.Sprintf("the top two candidates %d and %d differ by %.3f < %.3f",
			top.id, second.id, res.Margin, MinMargin)
	}
	if reason != "" {
		res.Evidence = fmt.Sprintf(
			"agent avatar match unavailable: %s (best %d %s, detail %.3f, list %.3f, second %d %.3f)",
			reason, top.id, top.name, top.detail, top.list, second.id, second.combined)
		return res
	}
	res.AgentID = top.id
	res.Evidence = fmt.Sprintf(
		"agent avatar match: agent %d (%s), detail %.3f, list %.3f, combined %.3f, second %d %.3f, margin %.3f",
		top.id, top.name, top.detail, top.list, top.combined, second.id, second.combined, res.Margin)
	return res
}

func (m *Matcher) activeCrossIDCollision(idx int, includeSkins, legacy bool) (int, bool) {
	peerMap := m.crossIDPeers
	if legacy {
		peerMap = m.legacyCrossIDPeers
	}
	peers := peerMap[idx]
	if len(peers) == 0 {
		return 0, false
	}
	bestPeer := 0
	for _, p := range peers {
		if !includeSkins && m.assets[p].isSkin {
			continue
		}
		if bestPeer == 0 || m.assets[p].id < bestPeer {
			bestPeer = m.assets[p].id
		}
	}
	return bestPeer, bestPeer != 0
}

// defaultMatcher is the process-wide matcher. The assets are immutable, so
// one decode is enough; a load failure stays a reported unknown rather
// than stopping a scan.
var (
	defaultOnce sync.Once
	defaultM    *Matcher
	defaultErr  error
)

func loadDefaultMatcher() (*Matcher, error) {
	defaultOnce.Do(func() {
		defaultM, defaultErr = New()
	})
	return defaultM, defaultErr
}

// Match identifies the equipper using the process-wide embedded matcher in
// legacy default-portrait circleBounds mode.
func Match(detail, list image.Image) Result {
	m, err := loadDefaultMatcher()
	if err != nil {
		return Result{Evidence: "agent avatar match unavailable: " + err.Error()}
	}
	return m.Match(detail, list)
}

// MatchWithOptions identifies the equipper using the process-wide embedded
// matcher with calibrated crop-local disc geometry and optional skins.
func MatchWithOptions(detail, list image.Image, opts MatchOptions) Result {
	m, err := loadDefaultMatcher()
	if err != nil {
		return Result{Evidence: "agent avatar match unavailable: " + err.Error()}
	}
	return m.MatchWithOptions(detail, list, opts)
}

// HasAvatar reports whether the catalog associates an embedded default
// avatar with the fairy numeric agent id.
func HasAvatar(id int) bool {
	agent, ok := zzz.LookupAgentByID(id)
	return ok && agent.Avatar != ""
}

// AvatarImage decodes one embedded default avatar at its native size. It
// exists for tests and diagnostics; matching itself uses normalized vectors.
func AvatarImage(id int) (image.Image, bool) {
	agent, ok := zzz.LookupAgentByID(id)
	if !ok || agent.Avatar == "" {
		return nil, false
	}
	return AssetImage(agent.Avatar)
}

// AssetImage decodes one embedded default or skin avatar by resource base
// name (without the .webp suffix) at its native 142x142 size.
func AssetImage(name string) (image.Image, bool) {
	if name == "" {
		return nil, false
	}
	data, err := embedded.ReadFile(assetDir + "/" + name + ".webp")
	if err != nil {
		return nil, false
	}
	img, err := webp.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false
	}
	return img, true
}

// EmbeddedAssetCount reports how many avatar files (default + skin) are
// embedded.
func EmbeddedAssetCount() int {
	entries, err := embedded.ReadDir(assetDir)
	if err != nil {
		return 0
	}
	return len(entries)
}

// normalizeAsset reduces one native portrait to four unit-normalized masked
// channel vectors packed contiguously and computes its masked-only collision
// signature. Fixed-geometry MatchWithOptions uses BiLinear downsampling to
// match GPU UI mipmap filtering; default portraits also retain a CatmullRom
// vector so legacy Match preserves its original scores and verdicts.
func normalizeAsset(id int, name string, isSkin bool, src image.Image) (asset, error) {
	rgba := image.NewRGBA(image.Rect(0, 0, MatchSize, MatchSize))
	xdraw.BiLinear.Scale(rgba, rgba.Bounds(), src, src.Bounds(), xdraw.Src, nil)
	raw := extractMaskedRaw(rgba)
	packed := make([]float32, 4*len(maskPoints))
	normalizeMaskedRawInto(raw, packed)
	a := asset{
		id:     id,
		name:   name,
		isSkin: isSkin,
		packed: packed,
		sig:    hashMaskedRaw(raw),
	}
	if !isSkin {
		legacyRGBA := image.NewRGBA(image.Rect(0, 0, MatchSize, MatchSize))
		xdraw.CatmullRom.Scale(legacyRGBA, legacyRGBA.Bounds(), src, src.Bounds(), xdraw.Src, nil)
		legacyRaw := extractMaskedRaw(legacyRGBA)
		legacyPacked := make([]float32, 4*len(maskPoints))
		normalizeMaskedRawInto(legacyRaw, legacyPacked)
		a.legacyPacked = legacyPacked
		a.legacySig = hashMaskedRaw(legacyRaw)
	}
	return a, nil
}

func extractMaskedRaw(img *image.RGBA) [4][]float32 {
	n := len(maskPoints)
	var raw [4][]float32
	for c := 0; c < 4; c++ {
		raw[c] = make([]float32, n)
	}
	for k, pt := range maskPoints {
		i := img.PixOffset(pt.X, pt.Y)
		r, g, b := img.Pix[i], img.Pix[i+1], img.Pix[i+2]
		raw[0][k] = float32(int(r)+int(g)+int(b)) / 3
		raw[1][k] = float32(r)
		raw[2][k] = float32(g)
		raw[3][k] = float32(b)
	}
	return raw
}

// normalizeMaskedRawInto writes four zero-mean, unit-L2-norm channel vectors
// sequentially into dst (which must have length 4*len(maskPoints)). Flat
// channels with near-zero variance are zero-filled so they contribute 0 to
// packed dot products.
func normalizeMaskedRawInto(raw [4][]float32, dst []float32) {
	n := len(maskPoints)
	if n == 0 {
		return
	}
	for c := 0; c < 4; c++ {
		src := raw[c]
		out := dst[c*n : (c+1)*n]
		var sum float64
		for _, v := range src {
			sum += float64(v)
		}
		mean := sum / float64(n)
		var sumSq float64
		for i, v := range src {
			d := float64(v) - mean
			out[i] = float32(d)
			sumSq += d * d
		}
		if sumSq <= 1e-6 {
			clear(out)
			continue
		}
		inv := float32(1.0 / math.Sqrt(sumSq))
		for i := range out {
			out[i] *= inv
		}
	}
}

func hashMaskedRaw(raw [4][]float32) [32]byte {
	h := sha256.New()
	var buf [4]byte
	for c := 0; c < 4; c++ {
		for _, v := range raw[c] {
			binary.LittleEndian.PutUint32(buf[:], math.Float32bits(v))
			_, _ = h.Write(buf[:])
		}
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

// legacyCropWindows detects the avatar circle via circleBounds, scales to
// MatchSize, and builds the 9 precomputed ±1-pixel shift windows.
func legacyCropWindows(img image.Image) ([]windowVec, bool) {
	rgba := toRGBA(img)
	if rgba == nil {
		return nil, false
	}
	sq, ok := circleBounds(rgba)
	if !ok {
		return nil, false
	}
	scaled := image.NewRGBA(image.Rect(0, 0, MatchSize, MatchSize))
	xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), rgba, sq, xdraw.Src, nil)
	size := MatchSize + 2*alignRadius
	gray, rgb := channelsPadded(scaled, alignRadius)

	winCount := (2*alignRadius + 1) * (2*alignRadius + 1)
	wins := make([]windowVec, 0, winCount)
	n := len(maskPoints)
	vecLen := 4 * n
	slab := make([]float32, winCount*vecLen)
	var raw [4][]float32
	for c := 0; c < 4; c++ {
		raw[c] = make([]float32, n)
	}
	for dy := -alignRadius; dy <= alignRadius; dy++ {
		for dx := -alignRadius; dx <= alignRadius; dx++ {
			offX, offY := alignRadius+dx, alignRadius+dy
			for k, pt := range maskPoints {
				j := (pt.Y+offY)*size + pt.X + offX
				raw[0][k] = gray[j]
				raw[1][k] = rgb[0][j]
				raw[2][k] = rgb[1][j]
				raw[3][k] = rgb[2][j]
			}
			start := len(wins) * vecLen
			packed := slab[start : start+vecLen]
			normalizeMaskedRawInto(raw, packed)
			wins = append(wins, windowVec{packed: packed, coarse: true})
		}
	}
	return wins, true
}

func isCoarseOffset(d, tol int) bool {
	if tol <= 1 {
		return true
	}
	return (d+tol)%2 == 0 || d == tol
}

// windowSlabPool recycles contiguous float32 slabs used by fixedCropWindows so
// hot-path per-disc matching does not allocate megabytes per call.
var windowSlabPool sync.Pool

func acquireWindowSlab(need int) ([]float32, func()) {
	var buf []float32
	if v := windowSlabPool.Get(); v != nil {
		if b, ok := v.(*[]float32); ok && cap(*b) >= need {
			buf = (*b)[:need]
			return buf, func() { windowSlabPool.Put(b) }
		}
	}
	b := make([]float32, need)
	return b, func() { windowSlabPool.Put(&b) }
}

// fixedCropWindows builds precomputed unit-normalized candidate windows
// directly over the bounded (cx, cy, diameter) search grid using bilinear
// sampling on maskPoints into one pooled contiguous slab. Every template
// reuses these windows without re-scaling or recomputing window
// means/variances. Callers must invoke the returned release function when
// done with the slice.
func fixedCropWindows(rgba *image.RGBA, g CropGeometry) ([]windowVec, func()) {
	b := rgba.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 8 || h < 8 {
		return nil, nil
	}
	maxX := float64(w) - 0.5
	maxY := float64(h) - 0.5
	count := (2*g.CenterTolX + 1) * (2*g.CenterTolY + 1) * (2*g.DiameterTol + 1)
	wins := make([]windowVec, 0, count)
	n := len(maskPoints)
	vecLen := 4 * n
	slab, release := acquireWindowSlab(count * vecLen)
	stride := rgba.Stride
	pix := rgba.Pix
	// Shared scratch buffer for raw channel extraction before normalization.
	var raw [4][]float32
	rawBuf := make([]float32, vecLen)
	for c := 0; c < 4; c++ {
		raw[c] = rawBuf[c*n : (c+1)*n]
	}
	maxMask := MaskRadius / (float64(MatchSize) / 2)

	for dd := -g.DiameterTol; dd <= g.DiameterTol; dd++ {
		diam := g.Diameter + float64(dd)
		if diam < 6 {
			continue
		}
		rad := diam / 2
		coarseD := dd == 0
		for dy := -g.CenterTolY; dy <= g.CenterTolY; dy++ {
			cy := g.CenterY + float64(dy)
			if cy-rad*maxMask < 0.5 || cy+rad*maxMask > maxY {
				continue
			}
			coarseY := coarseD && isCoarseOffset(dy, g.CenterTolY)
			for dx := -g.CenterTolX; dx <= g.CenterTolX; dx++ {
				cx := g.CenterX + float64(dx)
				if cx-rad*maxMask < 0.5 || cx+rad*maxMask > maxX {
					continue
				}
				for k := 0; k < n; k++ {
					fx := cx + maskNormX[k]*rad - 0.5
					fy := cy + maskNormY[k]*rad - 0.5
					x0 := int(fx)
					y0 := int(fy)
					if x0 < 0 {
						x0 = 0
					} else if x0 >= w-1 {
						x0 = w - 2
					}
					if y0 < 0 {
						y0 = 0
					} else if y0 >= h-1 {
						y0 = h - 2
					}
					tx := float32(fx - float64(x0))
					ty := float32(fy - float64(y0))
					w00 := (1 - tx) * (1 - ty)
					w10 := tx * (1 - ty)
					w01 := (1 - tx) * ty
					w11 := tx * ty
					i00 := y0*stride + x0*4
					i10 := i00 + 4
					i01 := i00 + stride
					i11 := i01 + 4
					r := w00*float32(pix[i00]) + w10*float32(pix[i10]) + w01*float32(pix[i01]) + w11*float32(pix[i11])
					gr := w00*float32(pix[i00+1]) + w10*float32(pix[i10+1]) + w01*float32(pix[i01+1]) + w11*float32(pix[i11+1])
					bl := w00*float32(pix[i00+2]) + w10*float32(pix[i10+2]) + w01*float32(pix[i01+2]) + w11*float32(pix[i11+2])
					raw[0][k] = (r + gr + bl) * (1.0 / 3.0)
					raw[1][k] = r
					raw[2][k] = gr
					raw[3][k] = bl
				}
				start := len(wins) * vecLen
				packed := slab[start : start+vecLen]
				normalizeMaskedRawInto(raw, packed)
				wins = append(wins, windowVec{
					packed: packed,
					coarse: coarseY && isCoarseOffset(dx, g.CenterTolX),
				})
			}
		}
	}
	return wins, release
}

func (a *asset) bestScore(wins []windowVec, legacy bool) float64 {
	best := -2.0
	ap := a.packed
	if legacy {
		ap = a.legacyPacked
	}
	for i := range wins {
		v := dotFloat32(ap, wins[i].packed) * 0.25
		if v > best {
			best = v
		}
	}
	return best
}

func dotFloat32(a, b []float32) float64 {
	n := len(a)
	if n == 0 || len(b) < n {
		return 0
	}
	_ = b[n-1]
	var s0, s1, s2, s3, s4, s5, s6, s7 float32
	i := 0
	for ; i+7 < n; i += 8 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
		s4 += a[i+4] * b[i+4]
		s5 += a[i+5] * b[i+5]
		s6 += a[i+6] * b[i+6]
		s7 += a[i+7] * b[i+7]
	}
	sum := float64((s0 + s1) + (s2 + s3) + (s4 + s5) + (s6 + s7))
	for ; i < n; i++ {
		sum += float64(a[i] * b[i])
	}
	return sum
}

// circleBounds finds the avatar's bright circular sprite inside a crop and
// returns the smallest square around it. Used only by legacy Match.
func circleBounds(img *image.RGBA) (image.Rectangle, bool) {
	b := img.Bounds()
	if b.Dx() < 8 || b.Dy() < 8 {
		return image.Rectangle{}, false
	}
	gray := make([]float64, 0, b.Dx()*b.Dy())
	border := make([]float64, 0, 2*(b.Dx()+b.Dy()))
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			v := (float64(r) + float64(g) + float64(bl)) / 3 / 257
			gray = append(gray, v)
			if x == b.Min.X || x == b.Max.X-1 || y == b.Min.Y || y == b.Max.Y-1 {
				border = append(border, v)
			}
		}
	}
	sort.Float64s(border)
	threshold := math.Max(25, math.Min(90, border[len(border)/2]+30))
	minX, minY, maxX, maxY := b.Max.X, b.Max.Y, b.Min.X-1, b.Min.Y-1
	bright := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if gray[(y-b.Min.Y)*b.Dx()+(x-b.Min.X)] <= threshold {
				continue
			}
			bright++
			if x < minX {
				minX = x
			}
			if x > maxX {
				maxX = x
			}
			if y < minY {
				minY = y
			}
			if y > maxY {
				maxY = y
			}
		}
	}
	if bright < (b.Dx()*b.Dy())/10 || maxX < minX || maxY < minY {
		return b, true
	}
	w, h := maxX-minX+1, maxY-minY+1
	if w < 4 || h < 4 {
		return b, true
	}
	short, long := w, h
	if short > long {
		short, long = long, short
	}
	if float64(short) < 0.4*float64(minInt(b.Dx(), b.Dy())) || float64(long) > 1.5*float64(short) {
		return b, true
	}
	side := long
	cx := (minX + maxX + 1) / 2
	cy := (minY + maxY + 1) / 2
	x0 := cx - side/2
	y0 := cy - side/2
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x0+side > b.Max.X {
		x0 = b.Max.X - side
	}
	if y0+side > b.Max.Y {
		y0 = b.Max.Y - side
	}
	sq := image.Rect(x0, y0, x0+side, y0+side)
	if sq.Dx() < b.Dx()/2 || sq.Dy() < b.Dy()/2 {
		return b, true
	}
	return sq, true
}

// maskPixel reports whether (x,y) lies inside the comparison disc.
func maskPixel(x, y int) bool {
	dx, dy := float64(x)-15.5, float64(y)-15.5
	return dx*dx+dy*dy <= MaskRadius*MaskRadius
}

// channelsPadded builds the padded comparison sample used by legacy Match.
func channelsPadded(img *image.RGBA, pad int) ([]float32, [3][]float32) {
	size := MatchSize + 2*pad
	gray := make([]float32, size*size)
	var rgb [3][]float32
	for c := 0; c < 3; c++ {
		rgb[c] = make([]float32, size*size)
	}
	for y := 0; y < MatchSize; y++ {
		for x := 0; x < MatchSize; x++ {
			i := img.PixOffset(x, y)
			r, g, b := img.Pix[i], img.Pix[i+1], img.Pix[i+2]
			j := (y+pad)*size + x + pad
			gray[j] = float32(int(r)+int(g)+int(b)) / 3
			rgb[0][j] = float32(r)
			rgb[1][j] = float32(g)
			rgb[2][j] = float32(b)
		}
	}
	return gray, rgb
}

func toRGBA(img image.Image) *image.RGBA {
	if img == nil || img.Bounds().Empty() {
		return nil
	}
	if r, ok := img.(*image.RGBA); ok && r.Bounds().Min == (image.Point{}) {
		return r
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	xdraw.Copy(dst, dst.Bounds().Min, img, b, xdraw.Src, nil)
	return dst
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
