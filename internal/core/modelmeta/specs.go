package modelmeta

// specs is the embedded upstream-spec catalog: verified metadata read
// from provider model definitions and model cards, never guessed.
// verifiedAt records when the entry was last checked against the source
// (YYYY-MM-DD).
var specs = []specEntry{
	{
		id:            "devin/swe-2-1",
		contextWindow: 262144,
		maxOutput:     65536,
		levels:        []string{"low", "medium", "high", "xhigh", "max"},
		tools:         true,
		vision:        true,
		source:        "models.router-for.me/devin_models.json (CLIProxyAPI v8.1.4)",
		verifiedAt:    "2026-12-29",
	},
	{
		id:            "devin/swe-2-1-lightning",
		contextWindow: 262144,
		maxOutput:     65536,
		levels:        []string{"low", "medium", "high", "xhigh", "max"},
		tools:         true,
		vision:        true,
		source:        "models.router-for.me/devin_models.json (CLIProxyAPI v8.1.4)",
		verifiedAt:    "2026-12-29",
	},
	{
		id:            "devin/swe-2",
		contextWindow: 262000,
		maxOutput:     128000,
		levels:        []string{"medium", "high", "max"},
		tools:         true,
		vision:        true,
		source:        "models.router-for.me/devin_models.json (CLIProxyAPI v8.1.4)",
		verifiedAt:    "2026-12-29",
	},
	{
		id:            "devin/swe-2-flash",
		contextWindow: 262144,
		maxOutput:     131072,
		levels:        []string{"medium", "high", "max"},
		tools:         true,
		// vision=false: host catalog v8.1.40 measures supported_input_
		// modalities=["text"] (P03 ground truth, docs/P03_DESIGN.md §1.2);
		// the earlier spec claim of vision was wrong — corrected 2026-12-31.
		vision:     false,
		source:     "models.router-for.me/devin_models.json (CLIProxyAPI v8.1.4); vision corrected by host catalog v8.1.40 (text-only)",
		verifiedAt: "2026-12-31",
	},
	{
		id:            "devin/deepseek-v4-1-flash-1017",
		contextWindow: 1048576,
		maxOutput:     384000,
		levels:        []string{"none", "low", "high", "max"},
		tools:         true,
		vision:        true,
		source:        "models.router-for.me/devin_models.json (CLIProxyAPI v8.1.4)",
		verifiedAt:    "2026-12-29",
	},
	{
		id:            "devin/deepseek-v4-1-flash-1214",
		contextWindow: 1048576,
		maxOutput:     384000,
		levels:        []string{"none", "low", "high", "max"},
		tools:         true,
		vision:        true,
		source:        "models.router-for.me/devin_models.json (live verification)",
		verifiedAt:    "2026-12-29",
	},
	{
		id:            "devin/deepseek-v4-flash",
		contextWindow: 1048576,
		maxOutput:     384000,
		levels:        []string{"high", "max"},
		tools:         true,
		// vision=false: host catalog v8.1.40 measures supported_input_
		// modalities=["text"] (P03 ground truth); the earlier spec claim
		// of vision was wrong — corrected 2026-12-31.
		vision:     false,
		source:     "models.router-for.me/devin_models.json (CLIProxyAPI v8.1.4); vision corrected by host catalog v8.1.40 (text-only)",
		verifiedAt: "2026-12-31",
	},
	{
		id:            "devin/deepseek-v4-pro",
		contextWindow: 1048576,
		maxOutput:     384000,
		levels:        []string{"high", "max"},
		tools:         true,
		// vision=false: host catalog v8.1.40 measures supported_input_
		// modalities=["text"] (P03 ground truth); the earlier spec claim
		// of vision was wrong — corrected 2026-12-31.
		vision:     false,
		source:     "models.router-for.me/devin_models.json (CLIProxyAPI v8.1.4); vision corrected by host catalog v8.1.40 (text-only)",
		verifiedAt: "2026-12-31",
	},
	{
		id:            "commandcode/deepseek/deepseek-v4.1-flash",
		contextWindow: 1000000,
		maxOutput:     393216,
		levels:        []string{"low", "high", "max"},
		tools:         true,
		vision:        true,
		source:        "api.commandcode.ai/provider/v1/models + HF DeepSeek-V4.1-Flash model card",
		verifiedAt:    "2026-11-27",
	},
}
