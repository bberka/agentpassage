export type EcoCategory = "acp" | "cli" | "http" | "clients";

export interface EcoIcon {
  src: string;
  /** When set, renders a monochrome SVG via CSS mask in this exact brand color. */
  tint?: string;
}

export interface EcoItem {
  cat: EcoCategory;
  name: string;
  meta: string;
  icon?: EcoIcon;
  fallback?: string;
}

const ACP_CDN = "https://cdn.agentclientprotocol.com/registry/v1/latest/";
const SI_CDN = "https://cdn.simpleicons.org/";

const acp = (slug: string, tint = "#e6edf3"): EcoIcon => ({
  src: `${ACP_CDN}${slug}.svg`,
  tint,
});
const si = (slug: string, hex?: string): EcoIcon => ({
  src: hex ? `${SI_CDN}${slug}/${hex}` : `${SI_CDN}${slug}`,
});

export const ECOSYSTEM_ITEMS: EcoItem[] = [
  // ACP Agents
  { cat: "acp", name: "Antigravity (agy)", meta: "agy acp · --gemini-dir", icon: acp("antigravity-acp", "#4285F4") },
  { cat: "acp", name: "Claude Code", meta: "claude-agent-acp", icon: acp("claude-acp", "#D97757") },
  { cat: "acp", name: "OpenAI Codex", meta: "codex-acp", icon: acp("codex-acp", "#10A37F") },
  { cat: "acp", name: "Gemini CLI", meta: "gemini --experimental-acp", icon: acp("gemini", "#8E75B2") },
  { cat: "acp", name: "OpenCode", meta: "opencode acp", icon: acp("opencode", "#38BDF8") },
  { cat: "acp", name: "Cursor Agent", meta: "cursor", icon: acp("cursor", "#E4E4E7") },
  { cat: "acp", name: "Pi Coding Agent", meta: "pi-acp", icon: acp("pi-acp", "#A78BFA") },
  { cat: "acp", name: "Cline", meta: "cline", icon: acp("cline", "#60A5FA") },
  { cat: "acp", name: "GitHub Copilot CLI", meta: "github-copilot-cli", icon: acp("github-copilot-cli", "#E6EDF3") },
  { cat: "acp", name: "Grok Build", meta: "grok-build", icon: acp("grok-build", "#F4F4F5") },
  { cat: "acp", name: "Kiro", meta: "kiro", icon: acp("kiro", "#9046FF") },
  { cat: "acp", name: "Goose", meta: "goose", icon: acp("goose", "#F59E0B") },
  { cat: "acp", name: "Amp", meta: "amp-acp", icon: acp("amp-acp", "#F97316") },
  { cat: "acp", name: "Auggie", meta: "auggie", icon: acp("auggie", "#34D399") },
  { cat: "acp", name: "Devin", meta: "devin", icon: acp("devin", "#2DD4BF") },
  { cat: "acp", name: "Factory Droid", meta: "factory-droid", icon: acp("factory-droid", "#FB7185") },
  { cat: "acp", name: "JetBrains Junie", meta: "junie", icon: acp("junie", "#22C55E") },
  { cat: "acp", name: "Kilo", meta: "kilo", icon: acp("kilo", "#FACC15") },
  { cat: "acp", name: "Kimi Code", meta: "kimi-code", icon: acp("kimi-code", "#38BDF8") },
  { cat: "acp", name: "Mistral Vibe", meta: "mistral-vibe", icon: acp("mistral-vibe", "#FA520F") },
  { cat: "acp", name: "Qwen Code", meta: "qwen-code", icon: acp("qwen-code", "#6366F1") },
  { cat: "acp", name: "MiniMax Code", meta: "minimax-code", icon: acp("minimax-code", "#F43F5E") },
  { cat: "acp", name: "Muse Code", meta: "muse-code", icon: acp("muse-code", "#C084FC") },
  { cat: "acp", name: "Poolside", meta: "poolside", icon: acp("poolside", "#38BDF8") },
  { cat: "acp", name: "Qoder", meta: "qoder", icon: acp("qoder", "#4ADE80") },
  { cat: "acp", name: "VTCode", meta: "vtcode", icon: acp("vtcode", "#60A5FA") },
  { cat: "acp", name: "Stakpak", meta: "stakpak", icon: acp("stakpak", "#FB923C") },
  { cat: "acp", name: "Cortex Code", meta: "cortex-code", icon: acp("cortex-code", "#29B5E8") },
  { cat: "acp", name: "CodeBuddy Code", meta: "codebuddy-code", icon: acp("codebuddy-code", "#34D399") },
  { cat: "acp", name: "GLM ACP Agent", meta: "glm-acp-agent", icon: acp("glm-acp-agent", "#60A5FA") },
  { cat: "acp", name: "DeepAgents", meta: "deepagents", icon: acp("deepagents", "#818CF8") },
  { cat: "acp", name: "Fast-Agent", meta: "fast-agent", icon: acp("fast-agent", "#FBBF24") },
  { cat: "acp", name: "Autohand", meta: "autohand", icon: acp("autohand", "#A3E635") },
  { cat: "acp", name: "Bob", meta: "bob", icon: acp("bob", "#38BDF8") },
  { cat: "acp", name: "Crow CLI", meta: "crow-cli", icon: acp("crow-cli", "#A1A1AA") },
  { cat: "acp", name: "Corust Agent", meta: "corust-agent", icon: acp("corust-agent", "#F97316") },
  { cat: "acp", name: "Dimcode", meta: "dimcode", icon: acp("dimcode", "#A78BFA") },
  { cat: "acp", name: "Dirac", meta: "dirac", icon: acp("dirac", "#2DD4BF") },
  { cat: "acp", name: "Harn", meta: "harn", icon: acp("harn", "#60A5FA") },
  { cat: "acp", name: "Kimchi", meta: "kimchi", icon: acp("kimchi", "#FB7185") },
  { cat: "acp", name: "Minion Code", meta: "minion-code", icon: acp("minion-code", "#FACC15") },
  { cat: "acp", name: "Nova", meta: "nova", icon: acp("nova", "#C084FC") },
  { cat: "acp", name: "Sigit", meta: "sigit", icon: acp("sigit", "#34D399") },
  { cat: "acp", name: "Agoragentic", meta: "agoragentic-acp", icon: acp("agoragentic-acp", "#60A5FA") },
  { cat: "acp", name: "Custom ACP", meta: "custom-acp · YAML", fallback: "wrench" },

  // CLI Providers
  { cat: "cli", name: "agy CLI", meta: "agy --print", icon: acp("antigravity-acp", "#4285F4") },
  { cat: "cli", name: "Claude CLI", meta: "claude --print", icon: acp("claude-acp", "#D97757") },
  { cat: "cli", name: "Codex CLI", meta: "codex exec", icon: acp("codex-acp", "#10A37F") },
  { cat: "cli", name: "OpenCode CLI", meta: "opencode run", icon: acp("opencode", "#38BDF8") },
  { cat: "cli", name: "Gemini CLI", meta: "gemini -p", icon: acp("gemini", "#8E75B2") },
  { cat: "cli", name: "Grok CLI", meta: "grok -p", icon: acp("grok-build", "#F4F4F5") },
  { cat: "cli", name: "Cursor CLI", meta: "cursor-agent --print", icon: acp("cursor", "#E4E4E7") },
  { cat: "cli", name: "Custom CLI", meta: "custom-cli", fallback: "terminal" },

  // HTTP & Local APIs (official brand colors)
  { cat: "http", name: "DeepSeek", meta: "deepseek · live balance", icon: si("deepseek", "4D6BFE") },
  { cat: "http", name: "OpenRouter", meta: "openrouter · live credits", icon: si("openrouter", "6366F1") },
  { cat: "http", name: "OpenRouter Free", meta: "openrouter-free", icon: si("openrouter", "34D399") },
  { cat: "http", name: "OpenCode Go", meta: "opencode-go", icon: acp("opencode", "#38BDF8") },
  { cat: "http", name: "OpenAI", meta: "openai", icon: si("openai", "10A37F") },
  { cat: "http", name: "Anthropic", meta: "anthropic", icon: si("anthropic", "D97757") },
  { cat: "http", name: "Google AI Studio", meta: "google", icon: si("googlegemini", "8E75B2") },
  { cat: "http", name: "Groq", meta: "groq", fallback: "zap" },
  { cat: "http", name: "Cloudflare Workers AI", meta: "cloudflare", icon: si("cloudflare", "F38020") },
  { cat: "http", name: "Together AI", meta: "together", fallback: "cpu" },
  { cat: "http", name: "Mistral AI", meta: "mistral", icon: si("mistralai", "FA520F") },
  { cat: "http", name: "xAI", meta: "xai", icon: si("x", "E6EDF3") },
  { cat: "http", name: "Ollama", meta: "ollama · local + idle-stop", icon: si("ollama", "E6EDF3") },
  { cat: "http", name: "LM Studio", meta: "lmstudio · local", fallback: "server" },
  { cat: "http", name: "llama.cpp server", meta: "llamacpp · local", fallback: "server" },
  { cat: "http", name: "vLLM", meta: "vllm · local", fallback: "server" },
  { cat: "http", name: "ComfyUI", meta: "comfyui · local images", fallback: "image" },
  { cat: "http", name: "Custom HTTP URL", meta: "custom · OpenAI-compat", fallback: "globe" },

  // IDE & Client Connectors (official brand colors)
  { cat: "clients", name: "T3 Code", meta: "apx connect t3code · ACP", fallback: "code" },
  { cat: "clients", name: "Zed", meta: "apx connect zed · ACP", icon: si("zedindustries", "38BDF8") },
  { cat: "clients", name: "Delta (Zed Agent IDE)", meta: "apx connect delta · ACP", icon: si("zedindustries", "60A5FA") },
  { cat: "clients", name: "JetBrains IDEs", meta: "apx connect jetbrains · ACP", icon: si("jetbrains", "FF318C") },
  { cat: "clients", name: "VS Code", meta: "apx connect vscode", icon: si("visualstudiocode", "007ACC") },
  { cat: "clients", name: "VS Code Insiders", meta: "apx connect vscode-insiders", icon: si("visualstudiocode", "24BFA5") },
  { cat: "clients", name: "VSCodium", meta: "apx connect vscodium", icon: si("vscodium", "2F80ED") },
  { cat: "clients", name: "Neovim", meta: "apx connect neovim · ACP", icon: si("neovim", "57A143") },
  { cat: "clients", name: "Continue.dev", meta: "apx connect continue", fallback: "code" },
  { cat: "clients", name: "Cursor", meta: "apx connect cursor", icon: acp("cursor", "#E4E4E7") },
  { cat: "clients", name: "Windsurf", meta: "apx connect windsurf", icon: si("windsurf", "09B6A2") },
  { cat: "clients", name: "Cline / Roo / Kilo", meta: "apx connect cline", icon: acp("cline", "#60A5FA") },
  { cat: "clients", name: "Claude Code", meta: "apx connect claude", icon: acp("claude-acp", "#D97757") },
  { cat: "clients", name: "Codex CLI", meta: "apx connect codex", icon: acp("codex-acp", "#10A37F") },
  { cat: "clients", name: "OpenCode", meta: "apx connect opencode", icon: acp("opencode", "#38BDF8") },
  { cat: "clients", name: "Gemini CLI", meta: "apx connect gemini", icon: acp("gemini", "#8E75B2") },
  { cat: "clients", name: "GitHub Copilot CLI", meta: "apx connect copilot", icon: acp("github-copilot-cli", "#E6EDF3") },
  { cat: "clients", name: "Pi Coding Agent", meta: "apx connect pi", icon: acp("pi-acp", "#A78BFA") },
  { cat: "clients", name: "Grok CLI", meta: "apx connect grok", icon: acp("grok-build", "#F4F4F5") },
  { cat: "clients", name: "Aider", meta: "apx connect aider", fallback: "terminal" },
  { cat: "clients", name: "Goose", meta: "apx connect goose", icon: acp("goose", "#F59E0B") },
  { cat: "clients", name: "Amp", meta: "apx connect amp", icon: acp("amp-acp", "#F97316") },
  { cat: "clients", name: "Kiro", meta: "apx connect kiro", icon: acp("kiro", "#9046FF") },
  { cat: "clients", name: "Warp", meta: "apx connect warp", icon: si("warp", "01A4FF") },
  { cat: "clients", name: "OpenHands", meta: "apx connect openhands", fallback: "bot" },
  { cat: "clients", name: "Charm Crush", meta: "apx connect crush", fallback: "terminal" },
  { cat: "clients", name: "Factory Droid", meta: "apx connect droid", icon: acp("factory-droid", "#FB7185") },
  { cat: "clients", name: "Mistral Vibe", meta: "apx connect mistral-vibe", icon: acp("mistral-vibe", "#FA520F") },
  { cat: "clients", name: "Qwen Code", meta: "apx connect qwen", icon: acp("qwen-code", "#6366F1") },
  { cat: "clients", name: "Kimi CLI", meta: "apx connect kimi", icon: acp("kimi-code", "#38BDF8") },
  { cat: "clients", name: "OpenClaw", meta: "apx connect openclaw", fallback: "bot" },
  { cat: "clients", name: "Vibe Kanban", meta: "apx connect vibe-kanban", fallback: "layers" },
  { cat: "clients", name: "Paseo", meta: "apx connect paseo", fallback: "code" },
  { cat: "clients", name: "GetBB (bb)", meta: "apx connect getbb", fallback: "terminal" },
  { cat: "clients", name: "Conductor / Emdash / Superset", meta: "apx connect conductor", fallback: "layers" },
  { cat: "clients", name: "Shell / Env", meta: "OPENAI_BASE_URL / ANTHROPIC_BASE_URL", fallback: "terminal" },
];
