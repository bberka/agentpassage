import * as React from "react";
import { Gauge, GitBranch, Plug, Terminal } from "lucide-react";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";

export function HeroTerminal() {
  return (
    <div className="rounded-xl border border-border bg-[#090b0f] overflow-hidden shadow-2xl shadow-black/40">
      <Tabs defaultValue="tui">
        <div className="flex items-center justify-between gap-2 border-b border-border bg-card/80 px-3 py-2">
          <TabsList className="h-7 bg-transparent p-0 gap-1">
            <TabsTrigger value="tui" className="font-mono text-xs px-2">
              <Terminal className="size-3.5" />
              apx
            </TabsTrigger>
            <TabsTrigger value="limits" className="font-mono text-xs px-2">
              <Gauge className="size-3.5" />
              limits
            </TabsTrigger>
            <TabsTrigger value="routing" className="font-mono text-xs px-2">
              <GitBranch className="size-3.5" />
              routing
            </TabsTrigger>
            <TabsTrigger value="connect" className="font-mono text-xs px-2">
              <Plug className="size-3.5" />
              connect
            </TabsTrigger>
          </TabsList>
          <span className="hidden sm:inline font-mono text-[11px] text-muted-foreground">
            127.0.0.1:8787
          </span>
        </div>

        <TabsContent value="tui" className="mt-0">
          <pre className="m-0 min-h-[280px] overflow-x-auto p-4 font-mono text-[12px] leading-6 text-zinc-300">
            <span className="font-bold text-white">◆ Accounts</span>
            {"                                    "}
            <span className="text-emerald-400">● serving</span>
            {"\n"}
            <span className="text-zinc-600">──────────────────────────────────────────────────────</span>
            {"\n"}
            <span className="text-sky-400">&gt;</span> claude/main{"      "}
            <span className="text-emerald-400">ready</span>   5h 14%   7d 28%{"   "}
            <span className="text-zinc-500">apx only</span>
            {"\n"}
            {"  "}agy/primary{"      "}
            <span className="text-amber-400">cool</span>    weekly 100%{"       "}
            <span className="text-zinc-500">resets 3d 4h</span>
            {"\n"}
            {"  "}agy/backup{"       "}
            <span className="text-emerald-400">ready</span>   weekly  19%{"       "}
            <span className="text-zinc-500">auto-continue</span>
            {"\n"}
            {"  "}codex/pro{"        "}
            <span className="text-emerald-400">ready</span>   5h  9%   7d 22%
            {"\n"}
            {"  "}deepseek/api{"     "}
            <span className="text-emerald-400">ready</span>   $14.80 left{"       "}
            <span className="text-zinc-500">round-robin</span>
            {"\n"}
            {"  "}ollama/local{"     "}
            <span className="text-emerald-400">ready</span>   local{"             "}
            <span className="text-zinc-500">idle-stop</span>
            {"\n\n"}
            <span className="text-zinc-500">
              a add  l limits  r routing  u usage  c connect  q quit
            </span>
          </pre>
        </TabsContent>

        <TabsContent value="limits" className="mt-0">
          <pre className="m-0 min-h-[280px] overflow-x-auto p-4 font-mono text-[12px] leading-6 text-zinc-300">
            <span className="text-emerald-400">$</span> apx limits set claude/main --every 7d --weekly 33 --apx-only on
            {"\n"}Updated the usage limits of claude/main.
            {"\n\n"}
            <span className="text-emerald-400">$</span> apx limits list
            {"\n"}claude/main   weekly: 4% of 33% used (7 day), 6d 11h left, apx only
            {"\n"}claude/main   weekly Fable: 0% of 33% used (7 day), 6d 11h left, apx only
            {"\n"}codex/pro     weekly: 11% of 14% used (daily), 9h 20m left, paced
            {"\n"}deepseek/api  balance USD: 0.42 of 2.00 used (daily), 9h 20m left
          </pre>
        </TabsContent>

        <TabsContent value="routing" className="mt-0">
          <pre className="m-0 min-h-[280px] overflow-x-auto p-4 font-mono text-[12px] leading-6 text-zinc-300">
            <span className="text-emerald-400">$</span> apx routing add &quot;agy/*&quot; --strategy failover \
            {"\n"}    --fallback &quot;codex/gpt-5,deepseek/deepseek-chat&quot;
            {"\n"}
            <span className="text-emerald-400">$</span> apx routing add &quot;deepseek/*&quot; --project work \
            {"\n"}    --accounts ds-work --strategy round-robin
            {"\n"}
            <span className="text-emerald-400">$</span> apx keys create laptop --role client --project work \
            {"\n"}    --models &quot;deepseek/*,claude/*&quot;
            {"\n"}
            <span className="text-emerald-400">$</span> apx privacy enable
            {"\n"}
            <span className="text-zinc-500">
              Reversible redaction active (keys, emails, phones, regex)
            </span>
          </pre>
        </TabsContent>

        <TabsContent value="connect" className="mt-0">
          <pre className="m-0 min-h-[280px] overflow-x-auto p-4 font-mono text-[12px] leading-6 text-zinc-300">
            <span className="text-emerald-400">$</span> apx connect t3code
            {"\n"}
            <span className="text-zinc-500">Preview changes to T3 Code ACP registry:</span>
            {"\n"}
            <span className="text-emerald-400">+ command: /home/user/.local/bin/apx</span>
            {"\n"}
            <span className="text-emerald-400">+ args:    [&quot;acp&quot;]</span>
            {"\n"}Apply changes? [y/N]: y
            {"\n"}
            <span className="text-emerald-400">Connected T3 Code.</span>
            {"\n\n"}
            <span className="text-zinc-500">
              Works with Zed, Delta, JetBrains, VS Code, Neovim, Cursor,
              {"\n"}Windsurf, Cline, Aider, Claude Code, Codex CLI &amp; 20+ more.
            </span>
          </pre>
        </TabsContent>
      </Tabs>
    </div>
  );
}
