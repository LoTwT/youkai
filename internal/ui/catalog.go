package ui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/LoTwT/youkai/internal/game/zzz"
)

// unreadOption is the explicit "not read" choice of every catalog picker.
// It maps to a JSON null, never to a plausible default.
const unreadOption = "（未读取）"

// reviewAttributes is the fixed attribute candidate order of the scan
// JSON contract. Labels resolve through zzz.LookupAttributeName, so the
// display names stay owned by the catalog package.
var reviewAttributes = []zzz.Attribute{
	zzz.AttrHealth,
	zzz.AttrAttack,
	zzz.AttrDefense,
	zzz.AttrCritRate,
	zzz.AttrCritDamage,
	zzz.AttrPenetration,
	zzz.AttrPenetrationRatio,
	zzz.AttrAnomalyProficiency,
	zzz.AttrAnomalyMastery,
	zzz.AttrImpact,
	zzz.AttrEnergyRegen,
	zzz.AttrPhysicalDamage,
	zzz.AttrFireDamage,
	zzz.AttrIceDamage,
	zzz.AttrElectricDamage,
	zzz.AttrEtherDamage,
	zzz.AttrWindDamage,
}

// reviewCatalogLimit bounds the enumeration below. The contract's set and
// agent ids are five-digit fairy entity ids; this revision's catalog
// package exposes lookup-by-id only, and the PR's file boundary keeps it
// untouched, so the picker enumerates the fixed catalog through the
// public lookup once per process instead of duplicating the tables.
const reviewCatalogLimit = 100000

var (
	catalogOnce        sync.Once
	catalogSetLabels   []string
	catalogAgentLabels []string
)

func enumerateCatalogOnce() {
	catalogOnce.Do(func() {
		for id := 0; id < reviewCatalogLimit; id++ {
			if set, ok := zzz.LookupSetByID(id); ok {
				catalogSetLabels = append(catalogSetLabels, fmt.Sprintf("%s（%d）", set.Name, set.ID))
			}
			if agent, ok := zzz.LookupAgentByID(id); ok {
				catalogAgentLabels = append(catalogAgentLabels, fmt.Sprintf("%s（%d）", agent.Name, agent.ID))
			}
		}
	})
}

// setChoices lists the fixed set candidates, with an unknown current id
// kept as its own option so a legacy value is never silently replaced.
func setChoices(current *int) []string {
	enumerateCatalogOnce()
	options := append([]string{unreadOption}, catalogSetLabels...)
	if current != nil {
		label := describeSet(*current)
		if !slices.Contains(options, label) {
			options = append(options, label)
		}
	}
	return options
}

// agentChoices lists the fixed agent candidates, keeping an unknown
// current id visible for correction.
func agentChoices(current *int) []string {
	enumerateCatalogOnce()
	options := append([]string{unreadOption}, catalogAgentLabels...)
	if current != nil {
		label := describeAgent(*current)
		if !slices.Contains(options, label) {
			options = append(options, label)
		}
	}
	return options
}

// attributeChoices lists the fixed affix-type candidates.
func attributeChoices(current *string) []string {
	options := []string{unreadOption}
	for _, attribute := range reviewAttributes {
		options = append(options, describeAttribute(string(attribute)))
	}
	if current != nil && *current != "" {
		label := describeAttribute(*current)
		if !slices.Contains(options, label) {
			options = append(options, label)
		}
	}
	return options
}

// unitChoices lists the units the affix type can carry. Both units are
// offered while the type is unread; the authoritative slot/main and
// substat rules still come from the detail parser at save time.
func unitChoices(attribute *string, current string) []string {
	allowed := []zzz.Unit{zzz.UnitFlat, zzz.UnitPercent}
	if attribute != nil {
		switch zzz.Attribute(*attribute) {
		case zzz.AttrHealth, zzz.AttrAttack, zzz.AttrDefense:
			// Both units are legal for these three.
		case zzz.AttrPenetration, zzz.AttrAnomalyProficiency:
			allowed = []zzz.Unit{zzz.UnitFlat}
		default:
			allowed = []zzz.Unit{zzz.UnitPercent}
		}
	}
	options := []string{unreadOption}
	for _, unit := range allowed {
		options = append(options, describeUnit(string(unit)))
	}
	if current = unitOptionValue(current); current != "" {
		label := describeUnit(current)
		if !slices.Contains(options, label) {
			options = append(options, label)
		}
	}
	return options
}

// slotChoices lists the six slots.
func slotChoices(current *int) []string {
	options := []string{unreadOption}
	for slot := 1; slot <= 6; slot++ {
		options = append(options, strconv.Itoa(slot))
	}
	if current != nil {
		value := strconv.Itoa(*current)
		if !slices.Contains(options, value) {
			options = append(options, value)
		}
	}
	return options
}

func managementChoices(current *string) []string {
	options := []string{
		unreadOption,
		"锁定（locked）",
		"弃置（discarded）",
		"无标记（none）",
	}
	if current != nil && *current != "" {
		label := describeManagement(*current)
		if !slices.Contains(options, label) {
			options = append(options, label)
		}
	}
	return options
}

func equippedChoices(current string) []string {
	options := []string{
		unreadOption,
		"已装备（equipped）",
		"未装备（unequipped）",
	}
	if current != "" {
		label := describeEquipped(current)
		if !slices.Contains(options, label) {
			options = append(options, label)
		}
	}
	return options
}

// describeSet is the fixed label of a set id: Chinese name primary, raw id secondary.
func describeSet(id int) string {
	if set, ok := zzz.LookupSetByID(id); ok {
		return fmt.Sprintf("%s（%d）", set.Name, set.ID)
	}
	return fmt.Sprintf("未知套装（%d）", id)
}

func describeAgent(id int) string {
	if agent, ok := zzz.LookupAgentByID(id); ok {
		return fmt.Sprintf("%s（%d）", agent.Name, agent.ID)
	}
	return fmt.Sprintf("未知代理人（%d）", id)
}

func describeAttribute(attribute string) string {
	if name, ok := zzz.LookupAttributeName(zzz.Attribute(attribute)); ok {
		return fmt.Sprintf("%s（%s）", name, attribute)
	}
	return fmt.Sprintf("未知词条（%s）", attribute)
}

func describeUnit(unit string) string {
	switch zzz.Unit(unit) {
	case zzz.UnitFlat:
		return "固定值"
	case zzz.UnitPercent:
		return "%"
	default:
		return fmt.Sprintf("未知单位（%s）", unit)
	}
}

// unitOptionValue keeps compact unit labels separate from canonical data.
// Unknown and legacy labels retain the existing picker-value contract.
func unitOptionValue(label string) string {
	switch label {
	case "固定值":
		return string(zzz.UnitFlat)
	case "%":
		return string(zzz.UnitPercent)
	default:
		return optionValue(label)
	}
}

func describeManagement(state string) string {
	switch state {
	case zzz.ManagementLocked:
		return "锁定（locked）"
	case zzz.ManagementDiscarded:
		return "弃置（discarded）"
	case zzz.ManagementNone:
		return "无标记（none）"
	default:
		return fmt.Sprintf("未知状态（%s）", state)
	}
}

func describeEquipped(state string) string {
	switch state {
	case zzz.EquippedStateEquipped:
		return "已装备（equipped）"
	case zzz.EquippedStateUnequipped:
		return "未装备（unequipped）"
	default:
		return fmt.Sprintf("未知状态（%s）", state)
	}
}

// optionValue returns the machine value of a picker label, empty for the
// explicit unread choice. Supports "<display name>（<value>）" and legacy
// "<value> <display name>" formats.
func optionValue(label string) string {
	if label == "" || label == unreadOption {
		return ""
	}
	if start := strings.LastIndex(label, "（"); start >= 0 && strings.HasSuffix(label, "）") {
		value := strings.TrimSpace(label[start+len("（") : len(label)-len("）")])
		if value != "" {
			return value
		}
	}
	value, _, _ := strings.Cut(label, " ")
	if value == unreadOption {
		return ""
	}
	return value
}

// intOption renders a nullable integer as a text box value / picker
// label, empty for null.
func intOption(value *int) string {
	if value == nil {
		return ""
	}
	return strconv.Itoa(*value)
}
