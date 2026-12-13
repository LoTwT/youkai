package app

import (
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"math"

	"github.com/LoTwT/youkai/internal/game/zzz/agentavatars"
	"github.com/LoTwT/youkai/internal/game/zzz/collect"
)

// ProjectDiscObservation turns one inventory capture into the application's
// observation: every declared line and context region is copied into its own
// RGBA, so the 8 MB frame is not retained, and the traversal's capture
// record travels along as provenance. The projection is injected into
// collect.Inventory because collect cannot import app (that would cycle).
//
// The context includes the detail and list equipped-agent avatars. When
// the traversal confirmed an equipped state and both avatar crops are
// present, the projection binds a deferred matcher over those two small
// copied crops so the collector goroutine stays off the ~30-40 ms matching
// hot path (preserving same-row pre-click frame reuse); admission
// persistence and recognition then resolve the cached verdict via
// Observation.EquippedAgent. A missing, ambiguous or low-confidence match
// leaves the id at zero, so the structured payload writes agentId=null
// instead of guessing.
//
// Every region must lie inside the capture's content region. A region that
// does not is a calibration or wiring error, not a disc to skip: the error
// names the role and rectangle and fails the admission.
func ProjectDiscObservation(obs collect.Observation) (any, error) {
	if obs.Image == nil {
		return nil, fmt.Errorf("app: project disc observation: the capture has no frame image")
	}
	lineImage, lineContent, lineRegions := obs.Image, obs.Content, obs.Lines
	if obs.LineImage != nil && len(obs.LineRegions) == len(obs.Lines) {
		lineImage, lineContent, lineRegions = obs.LineImage, obs.LineContent, obs.LineRegions
	}
	lines, err := projectRegionsFrom(lineImage, lineContent, obs.FrameID, obs.FadeGain, lineRegions, "line")
	if err != nil {
		return nil, err
	}
	context, err := projectRegionsFrom(obs.Image, obs.Content, obs.FrameID, obs.FadeGain, obs.Context, "context")
	if err != nil {
		return nil, err
	}
	agentID, agentEvidence, avatarMatch := prepareEquippedAgentMatch(obs, context)
	capture, err := json.Marshal(obs)
	if err != nil {
		return nil, fmt.Errorf("app: project disc observation: marshal capture: %w", err)
	}
	// Rarity is the traversal's calibrated quality verdict. It is copied
	// explicitly so the recognizer can attach it without parsing the
	// capture JSON or inferring a rarity from the recognized text.
	position := 0
	if obs.Page == collect.PageDriveStorage {
		position = obs.Position
	}
	return Observation{
		Lines:              lines,
		Context:            context,
		Position:           position,
		Rarity:             string(obs.Quality),
		ManagementState:    obs.ManagementState,
		ManagementEvidence: obs.ManagementEvidence,
		EquippedState:      obs.EquippedState,
		EquippedEvidence:   obs.EquippedEvidence,
		AgentID:            agentID,
		AgentIDEvidence:    agentEvidence,
		avatarMatch:        avatarMatch,
		Capture:            capture,
	}, nil
}

// prepareEquippedAgentMatch validates equipment presence and avatar crops
// immediately, returning a deferred matcher only when matching must evaluate
// pixels. Identity is deliberately not inferred for unequipped or unresolved
// states, and a missing avatar crop is reported immediately as unavailable.
// The deferred closure captures only the small copied avatar crops and
// geometry values, never the source frame.
func prepareEquippedAgentMatch(obs collect.Observation, context []LineCrop) (int, string, *deferredAgentMatch) {
	if obs.EquippedState != collect.EquippedStateEquipped {
		return 0, "agent avatar match not evaluated: the equipment state is not equipped", nil
	}
	detail, ok := contextCrop(context, collect.LineDetailAvatar)
	if !ok {
		return 0, "agent avatar match unavailable: the capture has no detail avatar crop", nil
	}
	list, ok := contextCrop(context, collect.LineListAvatar)
	if !ok {
		return 0, "agent avatar match unavailable: the capture has no list avatar crop", nil
	}
	if obs.AvatarMatch != nil {
		detailRegion, ok := contextRegion(obs.Context, collect.LineDetailAvatar)
		if !ok {
			return 0, "agent avatar match unavailable: the capture has no detail avatar region", nil
		}
		listRegion, ok := contextRegion(obs.Context, collect.LineListAvatar)
		if !ok {
			return 0, "agent avatar match unavailable: the capture has no list avatar region", nil
		}
		opts := agentavatars.MatchOptions{
			Detail:       toCropGeometry(obs.AvatarMatch.Detail, detailRegion.Rect),
			List:         toCropGeometry(obs.AvatarMatch.List, listRegion.Rect),
			IncludeSkins: obs.AvatarMatch.IncludeSkins,
		}
		detailImg, listImg := detail.Image, list.Image
		return 0, "", &deferredAgentMatch{
			run: func() (int, string) {
				res := agentavatars.MatchWithOptions(detailImg, listImg, opts)
				return res.AgentID, res.Evidence
			},
		}
	}
	detailImg, listImg := detail.Image, list.Image
	return 0, "", &deferredAgentMatch{
		run: func() (int, string) {
			res := agentavatars.Match(detailImg, listImg)
			return res.AgentID, res.Evidence
		},
	}
}

func contextRegion(regions []collect.LineRegion, role string) (collect.LineRegion, bool) {
	for _, r := range regions {
		if r.Role == role && !r.Rect.Empty() {
			return r, true
		}
	}
	return collect.LineRegion{}, false
}

func toCropGeometry(g collect.AvatarDiscGeometry, cropRect image.Rectangle) agentavatars.CropGeometry {
	return agentavatars.CropGeometry{
		CenterX:     g.CenterX - float64(cropRect.Min.X),
		CenterY:     g.CenterY - float64(cropRect.Min.Y),
		Diameter:    g.Diameter,
		CenterTolX:  g.CenterTolX,
		CenterTolY:  g.CenterTolY,
		DiameterTol: g.DiameterTol,
	}
}

// contextCrop finds one non-recognition context crop by role.
func contextCrop(crops []LineCrop, role string) (LineCrop, bool) {
	for _, crop := range crops {
		if crop.Role == role {
			return crop, crop.Image != nil
		}
	}
	return LineCrop{}, false
}

// projectRegionsFrom copies each region out of the captured frame. The source
// description preserves the frame identity and the region in frame pixels,
// so every evidence file is traceable to the capture it came from.
func projectRegionsFrom(img *image.RGBA, content image.Rectangle, frameID uint64, fadeGain float64, regions []collect.LineRegion, kind string) ([]LineCrop, error) {
	crops := make([]LineCrop, 0, len(regions))
	for _, region := range regions {
		if region.Role == "" {
			return nil, fmt.Errorf("app: project disc observation: %s region has no role", kind)
		}
		r := region.Rect
		if r.Empty() {
			return nil, fmt.Errorf("app: project disc observation: %s %q has an empty region", kind, region.Role)
		}
		if !r.In(content) {
			return nil, fmt.Errorf("app: project disc observation: %s %q region %v is outside the content region %v",
				kind, region.Role, r, content)
		}
		if !r.In(img.Bounds()) {
			return nil, fmt.Errorf("app: project disc observation: %s %q region %v is outside the capture bounds %v",
				kind, region.Role, r, img.Bounds())
		}
		crop := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
		draw.Draw(crop, crop.Bounds(), img, r.Min, draw.Src)
		if kind == "line" && fadeGain > 1.0 {
			applyFadeGain(crop, fadeGain)
		}
		crops = append(crops, LineCrop{
			Role:   region.Role,
			Source: fmt.Sprintf("frame %d rect %d,%d,%d,%d", frameID, r.Min.X, r.Min.Y, r.Max.X, r.Max.Y),
			Image:  crop,
		})
	}
	return crops, nil
}

// applyFadeGain inverts ZZZ's uniform CanvasGroup alpha fade-in on a copied
// detail text crop so mid-fade captures match full-brightness contrast for OCR
// without mutating the source frame or context crops.
func applyFadeGain(img *image.RGBA, gain float64) {
	if img == nil || gain <= 1.0 {
		return
	}
	if gain > 1.6 {
		gain = 1.6
	}
	var lut [256]uint8
	for i := range 256 {
		v := int(math.Round(float64(i) * gain))
		if v > 255 {
			v = 255
		}
		lut[i] = uint8(v)
	}
	pix := img.Pix
	for i := 0; i < len(pix); i += 4 {
		pix[i] = lut[pix[i]]
		pix[i+1] = lut[pix[i+1]]
		pix[i+2] = lut[pix[i+2]]
	}
}
