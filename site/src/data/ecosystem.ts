export type EcoCategory = "acp" | "cli" | "http" | "clients";

export interface EcoIcon {
  src: string;
  invert?: boolean;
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

const acp = (slug: string): EcoIcon => ({ src: `${ACP_CDN}${slug}.svg`, invert: true });
const si = (slug: string): EcoIcon => ({ src: `${SI_CDN}${slug}/e6edf3`, invert: false });

export const ECOSYSTEM_ITEMS: EcoItem[] = [
  // ACP Agents (official ACP Registry SVGs)
  { cat: "acp", name: "Antigravity (agy)", meta: "agy acp · --gemini-dir", icon: acp("antigravity-acp") },
  { cat: "acp", name: "Claude Code", meta: "claude-agent-acp", icon: acp("claude-acp") },
  { cat: "acp", name: "OpenAI Codex", meta: "codex-acp", icon: acp("codex-acp") },
  { cat: "acp", name: "Gemini CLI", meta: "gemini --experimental-acp", icon: acp("gemini") },
  { cat: "acp", name: "OpenCode", meta: "opencode acp", icon: acp("opencode") },
  { cat: "acp", name: "Cursor Agent", meta: "cursor", icon: acp("cursor") },
  { cat: "acp", name: "Pi Coding Agent", meta: "pi-acp", icon: acp("pi-acp") },
  { cat: "acp", name: "Cline", meta: "cline", icon: acp("cline") },
  { cat: "acp", name: "GitHub Copilot CLI", meta: "github-copilot-cli", icon: acp("github-copilot-cli") },
  { cat: "acp", name: "Grok Build", meta: "grok-build", icon: acp("grok-build") },
  { cat: "acp", name: "Kiro", meta: "kiro", icon: acp("kiro") },
  { cat: "acp", name: "Goose", meta: "goose", icon: acp("goose") },
  { cat: "acp", name: "Amp", meta: "amp-acp", icon: acp("amp-acp") },
  { cat: "acp", name: "Auggie", meta: "auggie", icon: acp("auggie") },
  { cat: "acp", name: "Devin", meta: "devin", icon: acp("devin") },
  { cat: "acp", name: "Factory Droid", meta: "factory-droid", icon: acp("factory-droid") },
  { cat: "acp", name: "JetBrains Junie", meta: "junie", icon: acp("junie") },
  { cat: "acp", name: "Kilo", meta: "kilo", icon: acp("kilo") },
  { cat: "acp", name: "Kimi Code", meta: "kimi-code", icon: acp("kimi-code") },
  { cat: "acp", name: "Mistral Vibe", meta: "mistral-vibe", icon: acp("mistral-vibe") },
  { cat: "acp", name: "Qwen Code", meta: "qwen-code", icon: acp("qwen-code") },
  { cat: "acp", name: "MiniMax Code", meta: "minimax-code", icon: acp("minimax-code") },
  { cat: "acp", name: "Muse Code", meta: "muse-code", icon: acp("muse-code") },
  { cat: "acp", name: "Poolside", meta: "poolside", icon: acp("poolside") },
  { cat: "acp", name: "Qoder", meta: "qoder", icon: acp("qoder") },
  { cat: "acp", name: "VTCode", meta: "vtcode", icon: acp("vtcode") },
  { cat: "acp", name: "Stakpak", meta: "stakpak", icon: acp("stakpak") },
  { cat: "acp", name: "Cortex Code", meta: "cortex-code", icon: acp("cortex-code") },
  { cat: "acp", name: "CodeBuddy Code", meta: "codebuddy-code", icon: acp("codebuddy-code") },
  { cat: "acp", name: "GLM ACP Agent", meta: "glm-acp-agent", icon: acp("glm-acp-agent") },
  { cat: "acp", name: "DeepAgents", meta: "deepagents", icon: acp("deepagents") },
  { cat: "acp", name: "Fast-Agent", meta: "fast-agent", icon: acp("fast-agent") },
  { cat: "acp", name: "Autohand", meta: "autohand", icon: acp("autohand") },
  { cat: "acp", name: "Bob", meta: "bob", icon: acp("bob") },
  { cat: "acp", name: "Crow CLI", meta: "crow-cli", icon: acp("crow-cli") },
  { cat: "acp", name: "Corust Agent", meta: "corust-agent", icon: acp("corust-agent") },
  { cat: "acp", name: "Dimcode", meta: "dimcode", icon: acp("dimcode") },
  { cat: "acp", name: "Dirac", meta: "dirac", icon: acp("dirac") },
  { cat: "acp", name: "Harn", meta: "harn", icon: acp("harn") },
  { cat: "acp", name: "Kimchi", meta: "kimchi", icon: acp("kimchi") },
  { cat: "acp", name: "Minion Code", meta: "minion-code", icon: acp("minion-code") },
  { cat: "acp", name: "Nova", meta: "nova", icon: acp("nova") },
  { cat: "acp", name: "Sigit", meta: "sigit", icon: acp("sigit") },
  { cat: "acp", name: "Agoragentic", meta: "agoragentic-acp", icon: acp("agoragentic-acp") },
  { cat: "acp", name: "Custom ACP", meta: "custom-acp · YAML", fallback: "wrench" },

  // CLI Providers
  { cat: "cli", name: "agy CLI", meta: "agy --print", icon: acp("antigravity-acp") },
  { cat: "cli", name: "Claude CLI", meta: "claude --print", icon: acp("claude-acp") },
  { cat: "cli", name: "Codex CLI", meta: "codex exec", icon: acp("codex-acp") },
  { cat: "cli", name: "OpenCode CLI", meta: "opencode run", icon: acp("opencode") },
  { cat: "cli", name: "Gemini CLI", meta: "gemini -p", icon: acp("gemini") },
  { cat: "cli", name: "Grok CLI", meta: "grok -p", icon: acp("grok-build") },
  { cat: "cli", name: "Cursor CLI", meta: "cursor-agent --print", icon: acp("cursor") },
  { cat: "cli", name: "Custom CLI", meta: "custom-cli", fallback: "terminal" },

  // HTTP & Local APIs
  { cat: "http", name: "DeepSeek", meta: "deepseek · live balance", icon: si("deepseek") },
  { cat: "http", name: "OpenRouter", meta: "openrouter · live credits", icon: si("openrouter") },
  { cat: "http", name: "OpenRouter Free", meta: "openrouter-free", icon: si("openrouter") },
  { cat: "http", name: "OpenCode Go", meta: "opencode-go", icon: acp("opencode") },
  { cat: "http", name: "OpenAI", meta: "openai", icon: si("openai") },
  { cat: "http", name: "Anthropic", meta: "anthropic", icon: si("anthropic") },
  { cat: "http", name: "Google AI Studio", meta: "google", icon: si("googlegemini") },
  { cat: "http", name: "Groq", meta: "groq", fallback: "zap" },
  { cat: "http", name: "Cloudflare Workers AI", meta: "cloudflare", icon: si("cloudflare") },
  { cat: "http", name: "Together AI", meta: "together", fallback: "cpu" },
  { cat: "http", name: "Mistral AI", meta: "mistral", icon: si("mistralai") },
  { cat: "http", name: "xAI", meta: "xai", icon: si("x") },
  { cat: "http", name: "Ollama", meta: "ollama · local + idle-stop", icon: si("ollama") },
  { cat: "http", name: "LM Studio", meta: "lmstudio · local", fallback: "server" },
  { cat: "http", name: "llama.cpp server", meta: "llamacpp · local", fallback: "server" },
  { cat: "http", name: "vLLM", meta: "vllm · local", fallback: "server" },
  { cat: "http", name: "ComfyUI", meta: "comfyui · local images", fallback: "image" },
  { cat: "http", name: "Custom HTTP URL", meta: "custom · OpenAI-compat", fallback: "globe" },

  // IDE & Client Connectors
  { cat: "clients", name: "T3 Code", meta: "apx connect t3code · ACP", fallback: "code" },
  { cat: "clients", name: "Zed", meta: "apx connect zed · ACP", icon: si("zedindustries") },
  { cat: "clients", name: "Delta (Zed Agent IDE)", meta: "apx connect delta · ACP", icon: si("zedindustries") },
  { cat: "clients", name: "JetBrains IDEs", meta: "apx connect jetbrains · ACP", icon: si("jetbrains") },
  { cat: "clients", name: "VS Code", meta: "apx connect vscode", icon: si("visualstudiocode") },
  { cat: "clients", name: "VS Code Insiders", meta: "apx connect vscode-insiders", icon: si("visualstudiocode") },
  { cat: "clients", name: "VSCodium", meta: "apx connect vscodium", icon: si("vscodium") },
  { cat: "clients", name: "Neovim", meta: "apx connect neovim · ACP", icon: si("neovim") },
  { cat: "clients", name: "Continue.dev", meta: "apx connect continue", fallback: "code" },
  { cat: "clients", name: "Cursor", meta: "apx connect cursor", icon: acp("cursor") },
  { cat: "clients", name: "Windsurf", meta: "apx connect windsurf", icon: si("windsurf") },
  { cat: "clients", name: "Cline / Roo / Kilo", meta: "apx connect cline", icon: acp("cline") },
  { cat: "clients", name: "Claude Code", meta: "apx connect claude", icon: acp("claude-acp") },
  { cat: "clients", name: "Codex CLI", meta: "apx connect codex", icon: acp("codex-acp") },
  { cat: "clients", name: "OpenCode", meta: "apx connect opencode", icon: acp("opencode") },
  { cat: "clients", name: "Gemini CLI", meta: "apx connect gemini", icon: acp("gemini") },
  { cat: "clients", name: "GitHub Copilot CLI", meta: "apx connect copilot", icon: acp("github-copilot-cli") },
  { cat: "clients", name: "Pi Coding Agent", meta: "apx connect pi", icon: acp("pi-acp") },
  { cat: "clients", name: "Grok CLI", meta: "apx connect grok", icon: acp("grok-build") },
  { cat: "clients", name: "Aider", meta: "apx connect aider", fallback: "terminal" },
  { cat: "clients", name: "Goose", meta: "apx connect goose", icon: acp("goose") },
  { cat: "clients", name: "Amp", meta: "apx connect amp", icon: acp("amp-acp") },
  { cat: "clients", name: "Kiro", meta: "apx connect kiro", icon: acp("kiro") },
  { cat: "clients", name: "Warp", meta: "apx connect warp", icon: si("warp") },
  { cat: "clients", name: "OpenHands", meta: "apx connect openhands", fallback: "bot" },
  { cat: "clients", name: "Charm Crush", meta: "apx connect crush", fallback: "terminal" },
  { cat: "clients", name: "Factory Droid", meta: "apx connect droid", icon: acp("factory-droid") },
  { cat: "clients", name: "Mistral Vibe", meta: "apx connect mistral-vibe", icon: acp("mistral-vibe") },
  { cat: "clients", name: "Qwen Code", meta: "apx connect qwen", icon: acp("qwen-code") },
  { cat: "clients", name: "Kimi CLI", meta: "apx connect kimi", icon: acp("kimi-code") },
  { cat: "clients", name: "OpenClaw", meta: "apx connect openclaw", fallback: "bot" },
  { cat: "clients", name: "Vibe Kanban", meta: "apx connect vibe-kanban", fallback: "layers" },
  { cat: "clients", name: "Paseo", meta: "apx connect paseo", fallback: "code" },
  { cat: "clients", name: "GetBB (bb)", meta: "apx connect getbb", fallback: "terminal" },
  { cat: "clients", name: "Conductor / Emdash / Superset", meta: "apx connect conductor", fallback: "layers" },
  { cat: "clients", name: "Shell / Env", meta: "OPENAI_BASE_URL / ANTHROPIC_BASE_URL", fallback: "terminal" },
];
