import * as React from "react";
import { Check, Copy, Terminal } from "lucide-react";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Button } from "@/components/ui/button";

const COMMANDS = {
  unix: {
    label: "Linux / macOS",
    icon: "https://cdn.simpleicons.org/gnubash/4EAA25",
    cmd: "curl -fsSL https://raw.githubusercontent.com/bberka/agentpassage/main/install.sh | sh",
  },
  win: {
    label: "PowerShell",
    icon: "",
    cmd: "irm https://raw.githubusercontent.com/bberka/agentpassage/main/install.ps1 | iex",
  },
  source: {
    label: "Source",
    icon: "https://cdn.simpleicons.org/git/F05032",
    cmd: "git clone https://github.com/bberka/agentpassage.git && cd agentpassage && make install",
  },
  go: {
    label: "go install",
    icon: "https://cdn.simpleicons.org/go/00ADD8",
    cmd: "go install github.com/bberka/agentpassage/cmd/apx@latest",
  },
} as const;

type Key = keyof typeof COMMANDS;

export function InstallCommand() {
  const [tab, setTab] = React.useState<Key>("unix");
  const [copied, setCopied] = React.useState(false);

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(COMMANDS[tab].cmd);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // ignore clipboard errors in restricted contexts
    }
  };

  return (
    <div className="rounded-xl border border-border bg-card overflow-hidden">
      <div className="flex items-center justify-between gap-2 border-b border-border bg-muted/40 px-2.5 py-2">
        <Tabs
          value={tab}
          onValueChange={(v) => {
            setTab(v as Key);
            setCopied(false);
          }}
          className="min-w-0 flex-1 overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
        >
          <TabsList className="h-7 bg-transparent p-0 gap-1">
            {(Object.keys(COMMANDS) as Key[]).map((k) => (
              <TabsTrigger key={k} value={k} className="font-mono text-xs px-2.5 py-1">
                {COMMANDS[k].icon ? (
                  <img
                    src={COMMANDS[k].icon}
                    alt=""
                    decoding="async"
                    className="size-3.5 shrink-0 object-contain"
                  />
                ) : (
                  <Terminal className="size-3.5 shrink-0 text-[#5391FE]" />
                )}
                {COMMANDS[k].label}
              </TabsTrigger>
            ))}
          </TabsList>
        </Tabs>

        <Button
          variant="outline"
          size="sm"
          onClick={handleCopy}
          className="h-7 px-2.5 font-mono text-xs shrink-0"
          aria-label="Copy install command"
        >
          {copied ? (
            <>
              <Check className="size-3.5 text-emerald-400" />
              <span className="text-emerald-400">Copied</span>
            </>
          ) : (
            <>
              <Copy className="size-3.5" />
              <span>Copy</span>
            </>
          )}
        </Button>
      </div>

      <pre className="m-0 whitespace-pre-wrap break-words bg-background px-4 py-3.5 font-mono text-[13px] leading-relaxed text-foreground">
        <code>{COMMANDS[tab].cmd}</code>
      </pre>
    </div>
  );
}
