export type EcoCategory = "acp" | "cli" | "http" | "clients";

export interface EcoIcon {
  src: string;
  invert?: boolean;
  tint?: string;
}

export interface EcoItem {
  /** The id apx uses; internal/connect/site_test.go checks it. */
  id: string;
  cat: EcoCategory;
  name: string;
  meta: string;
  icon?: EcoIcon;
  fallback?: string;
}

const ACP_CDN = "https://cdn.agentclientprotocol.com/registry/v1/latest/";
const SI_CDN = "https://cdn.simpleicons.org/";

const acp = (slug: string, tint?: string): EcoIcon => ({
  src: `${ACP_CDN}${slug}.svg`,
  invert: true,
  tint,
});
const si = (slug: string, hex?: string): EcoIcon => ({
  src: hex ? `${SI_CDN}${slug}/${hex}` : `${SI_CDN}${slug}`,
  tint: hex ? `#${hex}` : undefined,
});

export const ECOSYSTEM_ITEMS: EcoItem[] = [
  // ACP Agents
  { id: "agy", cat: "acp", name: "Antigravity (agy)", meta: "agy acp · --gemini-dir", icon: acp("antigravity-acp", "#4285F4") },
  { id: "claude", cat: "acp", name: "Claude Code", meta: "claude-agent-acp", icon: si("claude", "D97757") },
  { id: "codex", cat: "acp", name: "OpenAI Codex", meta: "codex-acp", icon: acp("codex-acp", "#10A37F") },
  { id: "gemini", cat: "acp", name: "Gemini CLI", meta: "API key or Enterprise", icon: si("googlegemini", "8E75B2") },
  { id: "opencode", cat: "acp", name: "OpenCode", meta: "opencode acp", icon: acp("opencode", "#38BDF8") },
  { id: "cursor", cat: "acp", name: "Cursor Agent", meta: "cursor", icon: si("cursor", "E4E4E7") },
  { id: "pi", cat: "acp", name: "Pi Coding Agent", meta: "pi-acp", icon: acp("pi-acp", "#A78BFA") },
  { id: "cline", cat: "acp", name: "Cline", meta: "cline", icon: acp("cline", "#60A5FA") },
  { id: "github-copilot-cli", cat: "acp", name: "GitHub Copilot CLI", meta: "github-copilot-cli", icon: si("githubcopilot", "E6EDF3") },
  { id: "grok", cat: "acp", name: "Grok Build", meta: "grok-build", icon: acp("grok-build", "#F4F4F5") },
  { id: "kiro", cat: "acp", name: "Kiro", meta: "kiro", icon: acp("kiro", "#9046FF") },
  { id: "goose", cat: "acp", name: "Goose", meta: "goose", icon: acp("goose", "#F59E0B") },
  { id: "amp-acp", cat: "acp", name: "Amp", meta: "amp-acp", icon: acp("amp-acp", "#F97316") },
  { id: "auggie", cat: "acp", name: "Auggie", meta: "auggie", icon: acp("auggie", "#34D399") },
  { id: "devin", cat: "acp", name: "Devin", meta: "devin", icon: acp("devin", "#2DD4BF") },
  { id: "factory-droid", cat: "acp", name: "Factory Droid", meta: "factory-droid", icon: acp("factory-droid", "#FB7185") },
  { id: "junie", cat: "acp", name: "JetBrains Junie", meta: "junie", icon: acp("junie", "#22C55E") },
  { id: "kilo", cat: "acp", name: "Kilo", meta: "kilo", icon: acp("kilo", "#FACC15") },
  { id: "kimi-code", cat: "acp", name: "Kimi Code", meta: "kimi-code", icon: acp("kimi-code", "#38BDF8") },
  { id: "mistral-vibe", cat: "acp", name: "Mistral Vibe", meta: "mistral-vibe", icon: si("mistralai", "FA520F") },
  { id: "qwen-code", cat: "acp", name: "Qwen Code", meta: "qwen-code", icon: acp("qwen-code", "#6366F1") },
  { id: "minimax-code", cat: "acp", name: "MiniMax Code", meta: "minimax-code", icon: acp("minimax-code", "#F43F5E") },
  { id: "muse-code", cat: "acp", name: "Muse Code", meta: "muse-code", icon: acp("muse-code", "#C084FC") },
  { id: "poolside", cat: "acp", name: "Poolside", meta: "poolside", icon: acp("poolside", "#38BDF8") },
  { id: "qoder", cat: "acp", name: "Qoder", meta: "qoder", icon: acp("qoder", "#4ADE80") },
  { id: "vtcode", cat: "acp", name: "VTCode", meta: "vtcode", icon: acp("vtcode", "#60A5FA") },
  { id: "stakpak", cat: "acp", name: "Stakpak", meta: "stakpak", icon: acp("stakpak", "#FB923C") },
  { id: "cortex-code", cat: "acp", name: "Cortex Code", meta: "cortex-code", icon: acp("cortex-code", "#29B5E8") },
  { id: "codebuddy-code", cat: "acp", name: "CodeBuddy Code", meta: "codebuddy-code", icon: acp("codebuddy-code", "#34D399") },
  { id: "glm-acp-agent", cat: "acp", name: "GLM ACP Agent", meta: "glm-acp-agent", icon: acp("glm-acp-agent", "#60A5FA") },
  { id: "deepagents", cat: "acp", name: "DeepAgents", meta: "deepagents", icon: acp("deepagents", "#818CF8") },
  { id: "fast-agent", cat: "acp", name: "Fast-Agent", meta: "fast-agent", icon: acp("fast-agent", "#FBBF24") },
  { id: "autohand", cat: "acp", name: "Autohand", meta: "autohand", icon: acp("autohand", "#A3E635") },
  { id: "bob", cat: "acp", name: "Bob", meta: "bob", icon: acp("bob", "#38BDF8") },
  { id: "crow-cli", cat: "acp", name: "Crow CLI", meta: "crow-cli", icon: acp("crow-cli", "#A1A1AA") },
  { id: "corust-agent", cat: "acp", name: "Corust Agent", meta: "corust-agent", icon: acp("corust-agent", "#F97316") },
  { id: "dimcode", cat: "acp", name: "Dimcode", meta: "dimcode", icon: acp("dimcode", "#A78BFA") },
  { id: "dirac", cat: "acp", name: "Dirac", meta: "dirac", icon: acp("dirac", "#2DD4BF") },
  { id: "harn", cat: "acp", name: "Harn", meta: "harn", icon: acp("harn", "#60A5FA") },
  { id: "kimchi", cat: "acp", name: "Kimchi", meta: "kimchi", icon: acp("kimchi", "#FB7185") },
  { id: "minion-code", cat: "acp", name: "Minion Code", meta: "minion-code", icon: acp("minion-code", "#FACC15") },
  { id: "nova", cat: "acp", name: "Nova", meta: "nova", icon: acp("nova", "#C084FC") },
  { id: "sigit", cat: "acp", name: "Sigit", meta: "sigit", icon: acp("sigit", "#34D399") },
  { id: "agoragentic-acp", cat: "acp", name: "Agoragentic", meta: "agoragentic-acp", icon: acp("agoragentic-acp", "#60A5FA") },
  { id: "kimi", cat: "acp", name: "Kimi CLI (legacy)", meta: "kimi acp", icon: acp("kimi", "#38BDF8") },
  { id: "hermes", cat: "acp", name: "Hermes Agent", meta: "hermes acp", fallback: "bot" },
  { id: "custom-acp", cat: "acp", name: "Custom ACP", meta: "custom-acp · YAML", fallback: "wrench" },

  // CLI Providers
  { id: "agy", cat: "cli", name: "agy CLI", meta: "agy --print", icon: acp("antigravity-acp", "#4285F4") },
  { id: "claude", cat: "cli", name: "Claude CLI", meta: "claude --print", icon: si("claude", "D97757") },
  { id: "codex", cat: "cli", name: "Codex CLI", meta: "codex exec", icon: acp("codex-acp", "#10A37F") },
  { id: "opencode", cat: "cli", name: "OpenCode CLI", meta: "opencode run", icon: acp("opencode", "#38BDF8") },
  { id: "gemini", cat: "cli", name: "Gemini CLI", meta: "API key or Enterprise", icon: si("googlegemini", "8E75B2") },
  { id: "grok", cat: "cli", name: "Grok CLI", meta: "grok -p", icon: acp("grok-build", "#F4F4F5") },
  { id: "cursor", cat: "cli", name: "Cursor CLI", meta: "cursor-agent --print", icon: si("cursor", "E4E4E7") },
  { id: "custom-cli", cat: "cli", name: "Custom CLI", meta: "custom-cli", fallback: "terminal" },

  // HTTP & Local APIs (official brand colors)
  { id: "deepseek", cat: "http", name: "DeepSeek", meta: "deepseek · live balance", icon: si("deepseek", "4D6BFE") },
  { id: "openrouter", cat: "http", name: "OpenRouter", meta: "openrouter · live credits", icon: si("openrouter", "6366F1") },
  { id: "openrouter-free", cat: "http", name: "OpenRouter Free", meta: "openrouter-free", icon: si("openrouter", "34D399") },
  { id: "kilo", cat: "http", name: "Kilo Gateway", meta: "kilo", icon: acp("kilo", "#FACC15") },
  { id: "kilo-free", cat: "http", name: "Kilo Free", meta: "kilo-free", icon: acp("kilo", "#34D399") },
  { id: "opencode-go", cat: "http", name: "OpenCode Go", meta: "opencode-go", icon: acp("opencode", "#38BDF8") },
  { id: "vercel-token-pass", cat: "http", name: "Vercel Token Pass", meta: "vercel-token-pass", icon: si("vercel", "E6EDF3") },
  { id: "openai", cat: "http", name: "OpenAI", meta: "openai", icon: acp("codex-acp", "#10A37F") },
  { id: "anthropic", cat: "http", name: "Anthropic", meta: "anthropic", icon: si("anthropic", "D97757") },
  { id: "google", cat: "http", name: "Google AI Studio", meta: "google", icon: si("googlegemini", "8E75B2") },
  { id: "groq", cat: "http", name: "Groq", meta: "groq", fallback: "zap" },
  { id: "cloudflare", cat: "http", name: "Cloudflare Workers AI", meta: "cloudflare", icon: si("cloudflare", "F38020") },
  { id: "nvidia", cat: "http", name: "NVIDIA NIM", meta: "nvidia", icon: si("nvidia", "76B900") },
  { id: "sambanova", cat: "http", name: "SambaNova Cloud", meta: "sambanova", fallback: "zap" },
  { id: "together", cat: "http", name: "Together AI", meta: "together", fallback: "cpu" },
  { id: "mistral", cat: "http", name: "Mistral AI", meta: "mistral", icon: si("mistralai", "FA520F") },
  { id: "xai", cat: "http", name: "xAI", meta: "xai", icon: si("x", "E6EDF3") },
  { id: "ollama", cat: "http", name: "Ollama", meta: "ollama · local + idle-stop", icon: si("ollama", "E6EDF3") },
  { id: "lmstudio", cat: "http", name: "LM Studio", meta: "lmstudio · local", fallback: "server" },
  { id: "llamacpp", cat: "http", name: "llama.cpp server", meta: "llamacpp · local", fallback: "server" },
  { id: "vllm", cat: "http", name: "vLLM", meta: "vllm · local", fallback: "server" },
  { id: "comfyui", cat: "http", name: "ComfyUI", meta: "comfyui · local images", fallback: "image" },
  { id: "custom", cat: "http", name: "Custom HTTP URL", meta: "custom · OpenAI-compat", fallback: "globe" },

  // IDE & Client Connectors (official brand colors)
  { id: "t3code", cat: "clients", name: "T3 Code", meta: "apx connect t3code · ACP", fallback: "code" },
  { id: "zed", cat: "clients", name: "Zed", meta: "apx connect zed · ACP", icon: si("zedindustries", "38BDF8") },
  { id: "delta", cat: "clients", name: "Delta (Zed Agent IDE)", meta: "apx connect delta · ACP", icon: si("zedindustries", "60A5FA") },
  { id: "jetbrains", cat: "clients", name: "JetBrains IDEs", meta: "apx connect jetbrains · ACP", icon: si("jetbrains", "FF318C") },
  { id: "vscode", cat: "clients", name: "VS Code", meta: "apx connect vscode", icon: si("vscodium", "007ACC") },
  { id: "vscode-insiders", cat: "clients", name: "VS Code Insiders", meta: "apx connect vscode-insiders", icon: si("vscodium", "24BFA5") },
  { id: "vscodium", cat: "clients", name: "VSCodium", meta: "apx connect vscodium", icon: si("vscodium", "2F80ED") },
  { id: "neovim", cat: "clients", name: "Neovim", meta: "apx connect neovim · ACP", icon: si("neovim", "57A143") },
  { id: "continue", cat: "clients", name: "Continue.dev", meta: "apx connect continue", fallback: "code" },
  { id: "cursor", cat: "clients", name: "Cursor", meta: "apx connect cursor", icon: si("cursor", "E4E4E7") },
  { id: "windsurf", cat: "clients", name: "Windsurf", meta: "apx connect windsurf", icon: si("windsurf", "09B6A2") },
  { id: "cline", cat: "clients", name: "Cline / Roo / Kilo", meta: "apx connect cline", icon: acp("cline", "#60A5FA") },
  { id: "claude", cat: "clients", name: "Claude Code", meta: "apx connect claude", icon: si("claude", "D97757") },
  { id: "codex", cat: "clients", name: "Codex CLI", meta: "apx connect codex", icon: acp("codex-acp", "#10A37F") },
  { id: "opencode", cat: "clients", name: "OpenCode", meta: "apx connect opencode", icon: acp("opencode", "#38BDF8") },
  { id: "gemini", cat: "clients", name: "Gemini CLI", meta: "apx connect gemini", icon: si("googlegemini", "8E75B2") },
  { id: "copilot", cat: "clients", name: "GitHub Copilot CLI", meta: "apx connect copilot", icon: si("githubcopilot", "E6EDF3") },
  { id: "pi", cat: "clients", name: "Pi Coding Agent", meta: "apx connect pi", icon: acp("pi-acp", "#A78BFA") },
  { id: "grok", cat: "clients", name: "Grok CLI", meta: "apx connect grok", icon: acp("grok-build", "#F4F4F5") },
  { id: "aider", cat: "clients", name: "Aider", meta: "apx connect aider", fallback: "terminal" },
  { id: "goose", cat: "clients", name: "Goose", meta: "apx connect goose", icon: acp("goose", "#F59E0B") },
  { id: "amp", cat: "clients", name: "Amp", meta: "apx connect amp", icon: acp("amp-acp", "#F97316") },
  { id: "kiro", cat: "clients", name: "Kiro", meta: "apx connect kiro", icon: acp("kiro", "#9046FF") },
  { id: "warp", cat: "clients", name: "Warp", meta: "apx connect warp", icon: si("warp", "01A4FF") },
  { id: "openhands", cat: "clients", name: "OpenHands", meta: "apx connect openhands", fallback: "bot" },
  { id: "crush", cat: "clients", name: "Charm Crush", meta: "apx connect crush", fallback: "terminal" },
  { id: "droid", cat: "clients", name: "Factory Droid", meta: "apx connect droid", icon: acp("factory-droid", "#FB7185") },
  { id: "vibe", cat: "clients", name: "Mistral Vibe", meta: "apx connect mistral-vibe", icon: acp("mistral-vibe", "#FA520F") },
  { id: "qwen", cat: "clients", name: "Qwen Code", meta: "apx connect qwen", icon: acp("qwen-code", "#6366F1") },
  { id: "kimi", cat: "clients", name: "Kimi CLI", meta: "apx connect kimi", icon: acp("kimi-code", "#38BDF8") },
  { id: "openclaw", cat: "clients", name: "OpenClaw", meta: "apx connect openclaw", fallback: "bot" },
  { id: "vibekanban", cat: "clients", name: "Vibe Kanban", meta: "apx connect vibe-kanban", fallback: "layers" },
  { id: "paseo", cat: "clients", name: "Paseo", meta: "apx connect paseo", fallback: "code" },
  { id: "bb", cat: "clients", name: "GetBB (bb)", meta: "apx connect getbb", fallback: "terminal" },
  { id: "conductor", cat: "clients", name: "Conductor / Emdash / Superset", meta: "apx connect conductor", fallback: "layers" },
  { id: "emacs", cat: "clients", name: "Emacs (agent-shell)", meta: "apx connect emacs · ACP", icon: si("gnuemacs", "7F5AB6") },
  { id: "obsidian", cat: "clients", name: "Obsidian (Agent Client)", meta: "apx connect obsidian · ACP", icon: si("obsidian", "7C3AED") },
  { id: "agy", cat: "clients", name: "Shell / Env", meta: "OPENAI_BASE_URL / ANTHROPIC_BASE_URL", fallback: "terminal" },
];
