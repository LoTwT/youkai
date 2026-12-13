package app

import (
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"testing"

	xdraw "golang.org/x/image/draw"

	"github.com/LoTwT/youkai/internal/game/zzz"
	"github.com/LoTwT/youkai/internal/game/zzz/agentavatars"
	"github.com/LoTwT/youkai/internal/game/zzz/collect"
)

// TestProjectDiscObservationMatchesAgentAvatar drives the pixel plumbing
// end to end: the layout's detail and list avatar regions are cropped into
// context evidence, the matcher accepts the synthetic embedded icon, and
// the structured payload carries the fairy numeric id with passed
// validation even though the record still needs review.
func TestProjectDiscObservationMatchesAgentAvatar(t *testing.T) {
	layout := collect.MacCloudLayout()
	asset, ok := agentavatars.AvatarImage(1311)
	if !ok {
		t.Fatal("AvatarImage(1311) failed")
	}
	frame := syntheticFrame(layout, asset)

	obs := collect.Observation{
		Image:              frame,
		Content:            image.Rect(0, 0, 900, 400),
		FrameID:            7,
		Quality:            collect.QualityS,
		ManagementState:    string(collect.ManagementNone),
		EquippedState:      collect.EquippedStateEquipped,
		ManagementEvidence: "list badge none",
		EquippedEvidence:   "detail and list avatars present",
		Context:            avatarContext(layout, 0),
	}
	projected, err := ProjectDiscObservation(obs)
	if err != nil {
		t.Fatalf("project: %v", err)
	}
	appObs, ok := projected.(Observation)
	if !ok {
		t.Fatalf("projection is %T, want app.Observation", projected)
	}
	if appObs.AgentID != 0 || appObs.AgentIDEvidence != "" {
		t.Fatalf("ProjectDiscObservation ran avatar matching synchronously: id=%d evidence=%q", appObs.AgentID, appObs.AgentIDEvidence)
	}
	agentID, agentEvidence := appObs.EquippedAgent()
	if agentID != 1311 {
		t.Fatalf("agentId = %d, want 1311 (%s)", agentID, agentEvidence)
	}
	if !strings.Contains(agentEvidence, "1311") {
		t.Fatalf("identity evidence does not name the agent: %s", agentEvidence)
	}
	if len(appObs.Context) != 4 {
		t.Fatalf("context crops = %d, want qualityBadge/selectedCell/detailAvatar/listAvatar", len(appObs.Context))
	}
	detail, ok := contextCrop(appObs.Context, collect.LineDetailAvatar)
	if !ok || detail.Image == nil || detail.Image.Bounds().Size() != image.Pt(44, 44) {
		t.Fatalf("detail avatar evidence = %+v", detail)
	}
	list, ok := contextCrop(appObs.Context, collect.LineListAvatar)
	if !ok || list.Image == nil || list.Image.Bounds().Size() != image.Pt(32, 32) {
		t.Fatalf("list avatar evidence = %+v", list)
	}

	structured := structuredDisc(appObs, detailLines())
	if structured == nil || structured.Data.Equipped == nil ||
		structured.Data.Equipped.AgentID == nil || *structured.Data.Equipped.AgentID != 1311 {
		t.Fatalf("structured equipped = %+v, want agentId 1311", structured)
	}
	if structured.Validation.Status != zzz.ValidationPassed {
		t.Fatalf("validation = %+v, want passed", structured.Validation)
	}
}

// TestProjectDiscObservationKeepsUnreliableIdentityNull covers the
// conservative paths: a detail/list mismatch, a missing avatar crop and an
// unequipped record all leave the id at zero.
func TestProjectDiscObservationKeepsUnreliableIdentityNull(t *testing.T) {
	layout := collect.MacCloudLayout()
	astra, ok := agentavatars.AvatarImage(1311)
	if !ok {
		t.Fatal("AvatarImage(1311) failed")
	}
	ellen, ok := agentavatars.AvatarImage(1191)
	if !ok {
		t.Fatal("AvatarImage(1191) failed")
	}
	frame := syntheticFrame(layout, astra)
	drawAvatar(frame, layout.AvatarRect(0), ellen)
	base := collect.Observation{
		Image:           frame,
		Content:         image.Rect(0, 0, 900, 400),
		FrameID:         8,
		Quality:         collect.QualityS,
		ManagementState: string(collect.ManagementNone),
		EquippedState:   collect.EquippedStateEquipped,
		Context:         avatarContext(layout, 0),
	}
	projected, err := ProjectDiscObservation(base)
	if err != nil {
		t.Fatalf("project mismatch: %v", err)
	}
	mismatch := projected.(Observation)
	if mismatchID, mismatchEvidence := mismatch.EquippedAgent(); mismatchID != 0 {
		t.Fatalf("mixed avatars produced agentId %d: %s", mismatchID, mismatchEvidence)
	}
	structured := structuredDisc(mismatch, detailLines())
	if structured.Data.Equipped.AgentID != nil || structured.Validation.Status != zzz.ValidationPassed {
		t.Fatalf("mixed avatars = %+v/%s, want null/passed with a warning",
			structured.Data.Equipped, structured.Validation.Status)
	}
	if len(structured.Validation.Issues) != 1 || structured.Validation.Issues[0].Severity != zzz.SeverityWarning {
		t.Fatalf("mixed avatars issues = %+v, want one warning", structured.Validation.Issues)
	}

	missing := base
	missing.Context = avatarContext(layout, 0)[:2]
	projected, err = ProjectDiscObservation(missing)
	if err != nil {
		t.Fatalf("project missing crop: %v", err)
	}
	if got := projected.(Observation); got.AgentID != 0 ||
		!strings.Contains(got.AgentIDEvidence, "no detail avatar crop") {
		t.Fatalf("missing crop = %d/%s, want unknown with the missing-crop reason",
			got.AgentID, got.AgentIDEvidence)
	}

	unequipped := base
	unequipped.EquippedState = collect.EquippedStateUnequipped
	projected, err = ProjectDiscObservation(unequipped)
	if err != nil {
		t.Fatalf("project unequipped: %v", err)
	}
	got := projected.(Observation)
	if got.AgentID != 0 || !strings.Contains(got.AgentIDEvidence, "not evaluated") {
		t.Fatalf("unequipped = %d/%s, want zero and not evaluated", got.AgentID, got.AgentIDEvidence)
	}
	structured = structuredDisc(got, detailLines())
	if structured.Data.Equipped == nil || structured.Data.Equipped.State != zzz.EquippedStateUnequipped ||
		structured.Data.Equipped.AgentID != nil || structured.Validation.Status != zzz.ValidationPassed {
		t.Fatalf("unequipped structured = %+v/%s, want unequipped/null/passed",
			structured.Data.Equipped, structured.Validation.Status)
	}
}

// avatarContext is the admission's non-recognition region list in the
// order collect.Layout.contextLines produces.
func avatarContext(layout collect.Layout, slot int) []collect.LineRegion {
	return []collect.LineRegion{
		{Role: collect.LineQualityBadge, Rect: layout.QualityBadge},
		{Role: collect.LineSelectedCell, Rect: layout.BorderRect(slot)},
		{Role: collect.LineDetailAvatar, Rect: layout.DetailAvatar},
		{Role: collect.LineListAvatar, Rect: layout.AvatarRect(slot)},
	}
}

// syntheticFrame builds a small frame containing the real layout's avatar
// regions with one embedded icon drawn into both. The frame is only large
// enough for the context regions; the matcher never needs the full frame.
func syntheticFrame(layout collect.Layout, detailAsset image.Image) *image.RGBA {
	frame := image.NewRGBA(image.Rect(0, 0, 900, 400))
	draw.Draw(frame, frame.Bounds(), &image.Uniform{C: color.RGBA{14, 13, 16, 255}}, image.Point{}, draw.Src)
	drawAvatar(frame, layout.DetailAvatar, detailAsset)
	drawAvatar(frame, layout.AvatarRect(0), detailAsset)
	return frame
}

// drawAvatar draws an embedded icon into a calibration region using the
// observed real-frame inner geometry: the detail circle is 33x33 at (+3,
// +4) inside its 44x44 probe; the list circle fills the 32x32 probe.
func drawAvatar(frame *image.RGBA, region image.Rectangle, asset image.Image) {
	if region.Dx() == 44 && region.Dy() == 44 {
		xdraw.CatmullRom.Scale(frame, image.Rect(region.Min.X+3, region.Min.Y+4, region.Min.X+36, region.Min.Y+37),
			asset, asset.Bounds(), xdraw.Over, nil)
		return
	}
	xdraw.CatmullRom.Scale(frame, region.Inset(1), asset, asset.Bounds(), xdraw.Over, nil)
}

// TestProjectDiscObservationStorageFixedGeometryAndJSONOmit drives the
// Windows 1080p drive-storage path end to end: frame-pixel AvatarMatchSpec
// disc coordinates are converted into crop-local coordinates, a skin
// portrait (1581 IconRoleCircle67_01) is identified despite bright
// yellow-green selection-border corners and edge-column horizontal drift,
// and AvatarMatch is omitted from marshaled JSON.
func TestProjectDiscObservationStorageFixedGeometryAndJSONOmit(t *testing.T) {
	layout := collect.StorageLayout()
	skin, ok := agentavatars.AssetImage("IconRoleCircle67_01")
	if !ok {
		t.Fatal("AssetImage(IconRoleCircle67_01) failed")
	}
	// Slot 8 is Row 1 Col 9 (rightmost edge column, where measured card disc
	// sits ~2px left of nominal CellAvatarDisc center).
	const slot = 8
	spec := layout.AvatarMatchSpecFor(slot)
	if spec == nil {
		t.Fatal("StorageLayout().AvatarMatchSpecFor(8) = nil")
	}

	frame := image.NewRGBA(layout.Content)
	draw.Draw(frame, frame.Bounds(), &image.Uniform{C: color.RGBA{14, 13, 16, 255}}, image.Point{}, draw.Src)

	// Paint yellow-green selection border into the card avatar crop's top-right
	// and right edges to verify fixed-geometry matching ignores corners.
	listRect := layout.AvatarRect(slot)
	sel := color.RGBA{225, 250, 20, 255}
	for y := listRect.Min.Y; y < listRect.Min.Y+10; y++ {
		for x := listRect.Max.X - 10; x < listRect.Max.X; x++ {
			frame.SetRGBA(x, y, sel)
		}
	}
	for y := listRect.Min.Y; y < listRect.Max.Y; y++ {
		for x := listRect.Max.X - 3; x < listRect.Max.X; x++ {
			frame.SetRGBA(x, y, sel)
		}
	}

	// Draw 31x31 detail disc centered at (1477.5, 336.5) -> [1462, 1493) x [321, 352).
	xdraw.CatmullRom.Scale(frame, image.Rect(1462, 321, 1493, 352), skin, skin.Bounds(), xdraw.Over, nil)
	// Draw 36x36 list disc shifted -2px left of spec.List.CenterX.
	lx0 := int(spec.List.CenterX - 2.0 - 18.0 + 0.5)
	ly0 := int(spec.List.CenterY - 18.0 + 0.5)
	xdraw.CatmullRom.Scale(frame, image.Rect(lx0, ly0, lx0+36, ly0+36), skin, skin.Bounds(), xdraw.Over, nil)

	obs := collect.Observation{
		Image:              frame,
		Content:            layout.Content,
		FrameID:            42,
		Quality:            collect.QualityS,
		ManagementState:    string(collect.ManagementNone),
		EquippedState:      collect.EquippedStateEquipped,
		ManagementEvidence: "list badge none",
		EquippedEvidence:   "detail and list avatars present",
		Context:            avatarContext(layout, slot),
		AvatarMatch:        spec,
	}

	// Verify AvatarMatch is never emitted into serialized Observation JSON.
	raw, err := json.Marshal(obs)
	if err != nil {
		t.Fatalf("marshal collect.Observation: %v", err)
	}
	if strings.Contains(string(raw), "AvatarMatch") || strings.Contains(string(raw), "IncludeSkins") {
		t.Fatalf("collect.Observation JSON leaked AvatarMatch: %s", raw)
	}

	projected, err := ProjectDiscObservation(obs)
	if err != nil {
		t.Fatalf("ProjectDiscObservation: %v", err)
	}
	appObs := projected.(Observation)
	if appObs.AgentID != 0 || appObs.AgentIDEvidence != "" {
		t.Fatalf("ProjectDiscObservation ran fixed-geometry avatar matching synchronously: id=%d evidence=%q", appObs.AgentID, appObs.AgentIDEvidence)
	}
	agentID, agentEvidence := appObs.EquippedAgent()
	if agentID != 1581 {
		t.Fatalf("agentId = %d, want 1581 (%s)", agentID, agentEvidence)
	}
	if !strings.Contains(agentEvidence, "IconRoleCircle67_01") {
		t.Fatalf("evidence did not record matched skin template: %s", agentEvidence)
	}
	// Verify observedPayload and structuredDisc both receive the resolved verdict.
	payloadRaw, err := observedPayload(appObs)
	if err != nil {
		t.Fatalf("observedPayload: %v", err)
	}
	var decoded struct {
		EquippedAgentID       int    `json:"equippedAgentId"`
		EquippedAgentEvidence string `json:"equippedAgentEvidence"`
	}
	if err := json.Unmarshal(payloadRaw, &decoded); err != nil {
		t.Fatalf("unmarshal observedPayload: %v", err)
	}
	if decoded.EquippedAgentID != 1581 || !strings.Contains(decoded.EquippedAgentEvidence, "IconRoleCircle67_01") {
		t.Fatalf("observedPayload = %+v, want id=1581 with IconRoleCircle67_01", decoded)
	}
	structured := structuredDisc(appObs, detailLines())
	if structured == nil || structured.Data.Equipped == nil ||
		structured.Data.Equipped.AgentID == nil || *structured.Data.Equipped.AgentID != 1581 {
		t.Fatalf("structured equipped = %+v, want agentId 1581", structured)
	}
}

// TestDeferredAgentMatchRunsOnceAcrossPersistenceAndRecognition checks that
// deferred matching runs exactly once even when admission persistence and
// recognition both read the observation.
func TestDeferredAgentMatchRunsOnceAcrossPersistenceAndRecognition(t *testing.T) {
	calls := 0
	obs := Observation{
		EquippedState: collect.EquippedStateEquipped,
		avatarMatch: &deferredAgentMatch{
			run: func() (int, string) {
				calls++
				return 1311, "agent avatar match: agent 1311 (synthetic)"
			},
		},
	}
	if calls != 0 {
		t.Fatalf("calls = %d before resolution, want 0", calls)
	}
	raw, err := observedPayload(obs)
	if err != nil {
		t.Fatalf("observedPayload: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls after observedPayload = %d, want 1", calls)
	}
	if !strings.Contains(string(raw), `"equippedAgentId":1311`) {
		t.Fatalf("observedPayload missing equippedAgentId: %s", raw)
	}
	structured := structuredDisc(obs, detailLines())
	if calls != 1 {
		t.Fatalf("calls after structuredDisc = %d, want 1 (memoized)", calls)
	}
	if structured == nil || structured.Data.Equipped == nil ||
		structured.Data.Equipped.AgentID == nil || *structured.Data.Equipped.AgentID != 1311 {
		t.Fatalf("structured equipped = %+v, want agentId 1311", structured)
	}
}

func BenchmarkProjectDiscObservationEquipped(b *testing.B) {
	layout := collect.StorageLayout()
	skin, ok := agentavatars.AssetImage("IconRoleCircle67_01")
	if !ok {
		b.Fatal("AssetImage(IconRoleCircle67_01) failed")
	}
	const slot = 8
	spec := layout.AvatarMatchSpecFor(slot)
	frame := image.NewRGBA(layout.Content)
	draw.Draw(frame, frame.Bounds(), &image.Uniform{C: color.RGBA{14, 13, 16, 255}}, image.Point{}, draw.Src)
	xdraw.CatmullRom.Scale(frame, image.Rect(1462, 321, 1493, 352), skin, skin.Bounds(), xdraw.Over, nil)
	lx0 := int(spec.List.CenterX - 18.0 + 0.5)
	ly0 := int(spec.List.CenterY - 18.0 + 0.5)
	xdraw.CatmullRom.Scale(frame, image.Rect(lx0, ly0, lx0+36, ly0+36), skin, skin.Bounds(), xdraw.Over, nil)

	obs := collect.Observation{
		Image:              frame,
		Content:            layout.Content,
		FrameID:            42,
		Quality:            collect.QualityS,
		Page:               collect.PageDriveStorage,
		Position:           3,
		ManagementState:    string(collect.ManagementLocked),
		EquippedState:      collect.EquippedStateEquipped,
		ManagementEvidence: "list badge locked",
		EquippedEvidence:   "detail and list avatars present",
		Lines:              layout.DetailLines,
		Context:            avatarContext(layout, slot),
		AvatarMatch:        spec,
	}
	b.ResetTimer()
	for b.Loop() {
		if _, err := ProjectDiscObservation(obs); err != nil {
			b.Fatal(err)
		}
	}
}
