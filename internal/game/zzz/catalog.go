// Package zzz is the ZZZ (Zenless Zone Zero) game adaptation: the drive-
// disc data tables copied once from fairy and, on top of them, the field
// parsing of one drive-disc detail page. Parsing covers the fixed text
// lines the recognition stage reads; page traversal, evidence and the
// wiring into the scan flow are later M2 work.
//
// The tables began as a one-time copy from the fairy repository at commit
// 726c9116eced4c528f11a71f612807d29d8678a4 (Nanoka 3.2 snapshot, 60
// agents and 30 drive-disc sets), taken 2026-10-18, and were extended
// against Nanoka 3.4 (65 agents and 32 drive-disc sets):
//
//   - sets and agents: packages/data/integrated/drive-discs and
//     packages/data/integrated/agents — the English detail name is the
//     public identity (fairy consumption spec), the Chinese display name
//     comes from details.zh.json, and the numeric source id is the fairy
//     entity id;
//   - main stats by slot and the ten substats:
//     packages/data/definitions/attributes/drive-disc-affixes.json;
//   - attribute identifiers: packages/shared/src/attributes.ts.
//
// The copy is deliberate and manual (architecture section 6): no JSON
// resources, no generator script. When the game adds sets or agents,
// extend the tables against fairy by hand and bump CatalogRevision. The
// zh-CN attribute display names of affixes.go come from the six-disc
// sample of internal/recognition/testdata plus nine names supplied by
// the user on 2026-10-18 and verified name-by-name against real client
// screens in the 2026-10-19 macOS sample round, which corrected ether
// to 以太伤害加成 (see there).
package zzz

// CatalogRevision identifies the revision of these data tables. It is the
// version the scan JSON contract records as catalog.revision and
// validationRules.version: bump it whenever table content changes, for
// example when new sets or agents are added after a game update, or a
// display name is corrected against real screens (revision 2: the ether
// correction of 2026-10-19; revision 3: the embedded circular-avatar
// association of 2026-10-20; revision 4: Nanoka 3.4 drive-disc sets
// 34300 星之碑 and 34400 赤翼夜曲; revision 5: Nanoka 3.4 agents
// 1601/1631/1641/1651/1661 and complete 65/65 circular avatars).
const CatalogRevision = "5"

// Set is one drive-disc set of the catalog. ID is fairy's numeric entity
// id and the public structured identity; Key is the internal readable
// alias derived from the fairy English name (first token lower-cased,
// remaining tokens capitalized, non-alphanumerics dropped), kept for
// diagnostics and internal lookups; Name is the zh-CN display name the
// detail page shows.
type Set struct {
	ID   int
	Key  string
	Name string
}

// Agent is one equipper agent of the catalog, addressed the same way as
// Set. Agents are not parsed by the detail-line parser of this package;
// the table exists so set and agent resolution share one catalog, and so
// the avatar matcher can associate a fairy numeric id with its embedded
// circular icon.
type Agent struct {
	ID   int
	Key  string
	Name string
	// Avatar is the required default embedded circular-icon resource base
	// name, taken from Nanoka's partner_info.icon_path (dropping directory
	// and .png) or derived from the character index icon (IconRole* ->
	// IconRoleCircle*) when partner_info.icon_path is absent. Every catalog
	// agent must carry a non-empty default Avatar; agentavatars.New fails if
	// any catalog entry is missing its default asset (optional alt-skin
	// portraits may remain absent when unavailable upstream).
	Avatar string
}

// sets and agents are the full Nanoka 3.4 catalogs, in fairy source-id
// order. The fairy numeric id is the primary identity; the English source
// name remains as a per-row comment and its derived key as the internal
// alias.
//
// Name is the fairy details.zh.json name verbatim, except for set 33700
// ("雪兔梦游仙境 "), whose upstream name carries a trailing space that is
// trimmed here so exact-name lookups work.
var sets = []Set{
	{ID: 31000, Key: "woodpeckerElectro", Name: "啄木鸟电音"},  // Woodpecker Electro
	{ID: 31100, Key: "pufferElectro", Name: "河豚电音"},       // Puffer Electro
	{ID: 31200, Key: "shockstarDisco", Name: "震星迪斯科"},     // Shockstar Disco
	{ID: 31300, Key: "freedomBlues", Name: "自由蓝调"},        // Freedom Blues
	{ID: 31400, Key: "hormonePunk", Name: "激素朋克"},         // Hormone Punk
	{ID: 31500, Key: "soulRock", Name: "灵魂摇滚"},            // Soul Rock
	{ID: 31600, Key: "swingJazz", Name: "摇摆爵士"},           // Swing Jazz
	{ID: 31800, Key: "chaosJazz", Name: "混沌爵士"},           // Chaos Jazz
	{ID: 31900, Key: "protoPunk", Name: "原始朋克"},           // Proto Punk
	{ID: 32200, Key: "infernoMetal", Name: "炎狱重金属"},       // Inferno Metal
	{ID: 32300, Key: "chaoticMetal", Name: "混沌重金属"},       // Chaotic Metal
	{ID: 32400, Key: "thunderMetal", Name: "雷暴重金属"},       // Thunder Metal
	{ID: 32500, Key: "polarMetal", Name: "极地重金属"},         // Polar Metal
	{ID: 32600, Key: "fangedMetal", Name: "獠牙重金属"},        // Fanged Metal
	{ID: 32700, Key: "branchBladeSong", Name: "折枝剑歌"},     // Branch & Blade Song
	{ID: 32800, Key: "astralVoice", Name: "静听嘉音"},         // Astral Voice
	{ID: 32900, Key: "shadowHarmony", Name: "如影相随"},       // Shadow Harmony
	{ID: 33000, Key: "phaethonSMelody", Name: "法厄同之歌"},    // Phaethon's Melody
	{ID: 33100, Key: "yunkuiTales", Name: "云岿如我"},         // Yunkui Tales
	{ID: 33200, Key: "kingOfTheSummit", Name: "山大王"},      // King of the Summit
	{ID: 33300, Key: "dawnSBloom", Name: "拂晓生花"},          // Dawn's Bloom
	{ID: 33400, Key: "moonlightLullaby", Name: "月光骑士颂"},   // Moonlight Lullaby
	{ID: 33500, Key: "whiteWaterBallad", Name: "沧浪行歌"},    // White Water Ballad
	{ID: 33600, Key: "shiningAria", Name: "流光咏叹"},         // Shining Aria
	{ID: 33700, Key: "bunnyInWonderland", Name: "雪兔梦游仙境"}, // Bunny in Wonderland
	{ID: 33800, Key: "notesFromTheChained", Name: "囚徒手记"}, // Notes From the Chained
	{ID: 33900, Key: "wutheringSalon", Name: "呼啸沙龙"},      // Wuthering Salon
	{ID: 34000, Key: "theSkyAblaze", Name: "拂晓行纪"},        // The Sky Ablaze
	{ID: 34100, Key: "featheredFate", Name: "谶羽之誓"},       // Feathered Fate
	{ID: 34200, Key: "thornedRose", Name: "荆棘玫瑰"},         // Thorned Rose
	{ID: 34300, Key: "monumentOfTheStar", Name: "星之碑"},    // Monument of the Star
	{ID: 34400, Key: "bloodwingNocturne", Name: "赤翼夜曲"},   // Bloodwing Nocturne
}

var agents = []Agent{
	{ID: 1011, Key: "anby", Name: "安比", Avatar: "IconRoleCircle01"},              // Anby
	{ID: 1021, Key: "nekomata", Name: "猫又", Avatar: "IconRoleCircle11"},          // Nekomata
	{ID: 1031, Key: "nicole", Name: "妮可", Avatar: "IconRoleCircle12"},            // Nicole
	{ID: 1041, Key: "soldier11", Name: "「11号」", Avatar: "IconRoleCircle05"},      // Soldier 11
	{ID: 1051, Key: "yidhari", Name: "伊德海莉", Avatar: "IconRoleCircle52"},         // Yidhari
	{ID: 1061, Key: "corin", Name: "可琳", Avatar: "IconRoleCircle09"},             // Corin
	{ID: 1071, Key: "caesar", Name: "凯撒", Avatar: "IconRoleCircle25"},            // Caesar
	{ID: 1081, Key: "billy", Name: "比利", Avatar: "IconRoleCircle10"},             // Billy
	{ID: 1091, Key: "miyabi", Name: "雅", Avatar: "IconRoleCircle13"},             // Miyabi
	{ID: 1101, Key: "koleda", Name: "珂蕾妲", Avatar: "IconRoleCircle14"},           // Koleda
	{ID: 1111, Key: "anton", Name: "安东", Avatar: "IconRoleCircle15"},             // Anton
	{ID: 1121, Key: "ben", Name: "本", Avatar: "IconRoleCircle16"},                // Ben
	{ID: 1131, Key: "soukaku", Name: "苍角", Avatar: "IconRoleCircle17"},           // Soukaku
	{ID: 1141, Key: "lycaon", Name: "莱卡恩", Avatar: "IconRoleCircle18"},           // Lycaon
	{ID: 1151, Key: "lucy", Name: "露西", Avatar: "IconRoleCircle27"},              // Lucy
	{ID: 1161, Key: "lighter", Name: "莱特", Avatar: "IconRoleCircle26"},           // Lighter
	{ID: 1171, Key: "burnice", Name: "柏妮思", Avatar: "IconRoleCircle32"},          // Burnice
	{ID: 1181, Key: "grace", Name: "格莉丝", Avatar: "IconRoleCircle20"},            // Grace
	{ID: 1191, Key: "ellen", Name: "艾莲", Avatar: "IconRoleCircle21"},             // Ellen
	{ID: 1201, Key: "harumasa", Name: "悠真", Avatar: "IconRoleCircle35"},          // Harumasa
	{ID: 1211, Key: "rina", Name: "丽娜", Avatar: "IconRoleCircle22"},              // Rina
	{ID: 1221, Key: "yanagi", Name: "柳", Avatar: "IconRoleCircle31"},             // Yanagi
	{ID: 1241, Key: "zhuYuan", Name: "朱鸢", Avatar: "IconRoleCircle23"},           // Zhu Yuan
	{ID: 1251, Key: "qingyi", Name: "青衣", Avatar: "IconRoleCircle29"},            // Qingyi
	{ID: 1261, Key: "jane", Name: "简", Avatar: "IconRoleCircle24"},               // Jane
	{ID: 1271, Key: "seth", Name: "赛斯", Avatar: "IconRoleCircle30"},              // Seth
	{ID: 1281, Key: "piper", Name: "派派", Avatar: "IconRoleCircle28"},             // Piper
	{ID: 1291, Key: "hugo", Name: "雨果", Avatar: "IconRoleCircle42"},              // Hugo
	{ID: 1301, Key: "orphieMagus", Name: "奥菲丝&「鬼火」", Avatar: "IconRoleCircle49"}, // Orphie & Magus
	{ID: 1311, Key: "astraYao", Name: "耀嘉音", Avatar: "IconRoleCircle36"},         // Astra Yao
	{ID: 1321, Key: "evelyn", Name: "伊芙琳", Avatar: "IconRoleCircle37"},           // Evelyn
	{ID: 1331, Key: "vivian", Name: "薇薇安", Avatar: "IconRoleCircle41"},           // Vivian
	{ID: 1341, Key: "zhao", Name: "照", Avatar: "IconRoleCircle56"},               // Zhao
	{ID: 1351, Key: "pulchra", Name: "波可娜", Avatar: "IconRoleCircle38"},          // Pulchra
	{ID: 1361, Key: "trigger", Name: "「扳机」", Avatar: "IconRoleCircle39"},         // Trigger
	{ID: 1371, Key: "yixuan", Name: "仪玄", Avatar: "IconRoleCircle44"},            // Yixuan
	{ID: 1381, Key: "soldier0Anby", Name: "零号·安比", Avatar: "IconRoleCircle40"},   // Soldier 0 - Anby
	{ID: 1391, Key: "juFufu", Name: "橘福福", Avatar: "IconRoleCircle43"},           // Ju Fufu
	{ID: 1401, Key: "alice", Name: "爱丽丝", Avatar: "IconRoleCircle46"},            // Alice
	{ID: 1411, Key: "yuzuha", Name: "柚叶", Avatar: "IconRoleCircle47"},            // Yuzuha
	{ID: 1421, Key: "panYinhu", Name: "潘引壶", Avatar: "IconRoleCircle45"},         // Pan Yinhu
	{ID: 1431, Key: "yeShunguang", Name: "叶瞬光", Avatar: "IconRoleCircle55"},      // Ye Shunguang
	{ID: 1441, Key: "manato", Name: "真斗", Avatar: "IconRoleCircle51"},            // Manato
	{ID: 1451, Key: "lucia", Name: "卢西娅", Avatar: "IconRoleCircle50"},            // Lucia
	{ID: 1461, Key: "seed", Name: "「席德」", Avatar: "IconRoleCircle48"},            // Seed
	{ID: 1471, Key: "banyue", Name: "般岳", Avatar: "IconRoleCircle53"},            // Banyue
	{ID: 1481, Key: "dialyn", Name: "琉音", Avatar: "IconRoleCircle54"},            // Dialyn
	{ID: 1491, Key: "sunna", Name: "千夏", Avatar: "IconRoleCircle58"},             // Sunna
	{ID: 1501, Key: "aria", Name: "爱芮", Avatar: "IconRoleCircle57"},              // Aria
	{ID: 1511, Key: "nangongYu", Name: "南宫羽", Avatar: "IconRoleCircle59"},        // Nangong Yu
	{ID: 1521, Key: "cissia", Name: "希希芙", Avatar: "IconRoleCircle60"},           // Cissia
	{ID: 1531, Key: "starlightBilly", Name: "星徽·比利", Avatar: "IconRoleCircle62"}, // Starlight - Billy
	{ID: 1541, Key: "promeia", Name: "普罗米娅", Avatar: "IconRoleCircle61"},         // Promeia
	{ID: 1551, Key: "pyrois", Name: "佩洛伊斯", Avatar: "IconRoleCircle63"},          // Pyrois
	{ID: 1561, Key: "velina", Name: "维琳娜", Avatar: "IconRoleCircle64"},           // Velina
	{ID: 1571, Key: "norma", Name: "诺姆", Avatar: "IconRoleCircle65"},             // Norma
	{ID: 1581, Key: "remielle", Name: "蕾米埃尔", Avatar: "IconRoleCircle67"},        // Remielle
	{ID: 1591, Key: "sigrid", Name: "希格莉德", Avatar: "IconRoleCircle66"},          // Sigrid
	{ID: 1601, Key: "sunbringer", Name: "挽昼", Avatar: "IconRoleCircle1601"},      // Sunbringer
	{ID: 1611, Key: "claret", Name: "克拉蕾", Avatar: "IconRoleCircle1611"},         // Claret
	{ID: 1621, Key: "roxy", Name: "洛克茜", Avatar: "IconRoleCircle68"},             // Roxy
	{ID: 1631, Key: "severian", Name: "赛维里安", Avatar: "IconRoleCircle1631"},      // Severian
	{ID: 1641, Key: "phoenix", Name: "菲欧妮", Avatar: "IconRoleCircle1641"},        // Phoenix
	{ID: 1651, Key: "kafka", Name: "卡芙卡", Avatar: "IconRoleCircle1651"},          // Kafka
	{ID: 1661, Key: "robin", Name: "知更鸟", Avatar: "IconRoleCircle1661"},          // Robin
}

// setByName, setByID and setByKey index the set table; agentByName,
// agentByID and agentByKey index the agents. Lookups are exact — no
// trimming, no case folding. The numeric fairy id is the public identity;
// the key is an internal alias only.
var (
	setByName   = make(map[string]Set, len(sets))
	setByID     = make(map[int]Set, len(sets))
	setByKey    = make(map[string]Set, len(sets))
	agentByName = make(map[string]Agent, len(agents))
	agentByID   = make(map[int]Agent, len(agents))
	agentByKey  = make(map[string]Agent, len(agents))
)

func init() {
	for _, s := range sets {
		setByName[s.Name] = s
		setByID[s.ID] = s
		setByKey[s.Key] = s
	}
	for _, a := range agents {
		agentByName[a.Name] = a
		agentByID[a.ID] = a
		agentByKey[a.Key] = a
	}
}

// LookupSetByName resolves a zh-CN set display name to its catalog entry.
func LookupSetByName(name string) (Set, bool) {
	s, ok := setByName[name]
	return s, ok
}

// LookupSetByID resolves a fairy numeric set id to its catalog entry.
func LookupSetByID(id int) (Set, bool) {
	s, ok := setByID[id]
	return s, ok
}

// LookupSetByKey resolves the internal readable set alias to its catalog
// entry. The alias is not part of the public structured data.
func LookupSetByKey(key string) (Set, bool) {
	s, ok := setByKey[key]
	return s, ok
}

// LookupAgentByName resolves a zh-CN agent display name to its catalog
// entry.
func LookupAgentByName(name string) (Agent, bool) {
	a, ok := agentByName[name]
	return a, ok
}

// LookupAgentByID resolves a fairy numeric agent id to its catalog entry.
func LookupAgentByID(id int) (Agent, bool) {
	a, ok := agentByID[id]
	return a, ok
}

// LookupAgentByKey resolves the internal readable agent alias to its
// catalog entry. The alias is not part of the public structured data.
func LookupAgentByKey(key string) (Agent, bool) {
	a, ok := agentByKey[key]
	return a, ok
}

// agentSkinAvatars maps fairy numeric agent ids to optional alternate-outfit
// circular avatar base names available in Nanoka 3.4 (27 portraits across 21
// agents). Alternate skins whose IconRoleCircle asset is absent upstream
// (currently 1601_01 Sunbringer and 1661_01 Robin) are intentionally omitted
// so those outfits resolve to unknown rather than guessing.
var agentSkinAvatars = map[int][]string{
	1031: {"IconRoleCircle12_01"},
	1091: {"IconRoleCircle13_01"},
	1151: {"IconRoleCircle27_01"},
	1191: {"IconRoleCircle21_01"},
	1261: {"IconRoleCircle24_01"},
	1311: {"IconRoleCircle36_01"},
	1331: {"IconRoleCircle41_01"},
	1371: {"IconRoleCircle44_01"},
	1401: {"IconRoleCircle46_01"},
	1411: {"IconRoleCircle47_01"},
	1421: {"IconRoleCircle45_01"},
	1431: {"IconRoleCircle55_01"},
	1441: {"IconRoleCircle51_01"},
	1491: {"IconRoleCircle58_01", "IconRoleCircle58_02"},
	1501: {"IconRoleCircle57_01", "IconRoleCircle57_02"},
	1511: {"IconRoleCircle59_01", "IconRoleCircle59_02"},
	1561: {"IconRoleCircle64_01"},
	1581: {"IconRoleCircle67_01", "IconRoleCircle67_02", "IconRoleCircle67_03"},
	1591: {"IconRoleCircle66_01"},
	1631: {"IconRoleCircle1631_01"},
	1641: {"IconRoleCircle1641_01", "IconRoleCircle1641_02"},
}

// Agents returns a copy of the complete agent table in fairy source-id
// order. The avatar matcher uses it to bind embedded icons to ids without
// duplicating the catalog.
func Agents() []Agent {
	out := make([]Agent, len(agents))
	copy(out, agents)
	return out
}

// AgentSkinAvatars returns a copy of the optional alternate-outfit circular
// avatar base names for a fairy numeric agent id, or nil when none are
// embedded.
func AgentSkinAvatars(id int) []string {
	skins := agentSkinAvatars[id]
	if len(skins) == 0 {
		return nil
	}
	out := make([]string, len(skins))
	copy(out, skins)
	return out
}
