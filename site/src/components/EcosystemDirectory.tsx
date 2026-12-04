import * as React from "react";
import {
  Bot,
  ChevronDown,
  ChevronUp,
  Code2,
  Cpu,
  Globe,
  Image as ImageIcon,
  Layers,
  Search,
  Server,
  Terminal,
  Wrench,
  Zap,
} from "lucide-react";
import { ECOSYSTEM_ITEMS, type EcoCategory, type EcoItem } from "@/data/ecosystem";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";

function FallbackIcon({ name }: { name?: string }) {
  const cls = "size-4 text-muted-foreground";
  switch (name) {
    case "wrench":
      return <Wrench className={cls} />;
    case "zap":
      return <Zap className={cls} />;
    case "cpu":
      return <Cpu className={cls} />;
    case "server":
      return <Server className={cls} />;
    case "image":
      return <ImageIcon className={cls} />;
    case "globe":
      return <Globe className={cls} />;
    case "code":
      return <Code2 className={cls} />;
    case "bot":
      return <Bot className={cls} />;
    case "layers":
      return <Layers className={cls} />;
    default:
      return <Terminal className={cls} />;
  }
}

function ItemIcon({ item }: { item: EcoItem }) {
  const [failed, setFailed] = React.useState(false);
  return (
    <span className="flex size-8 shrink-0 items-center justify-center rounded-lg border border-border bg-background overflow-hidden">
      {item.icon && !failed ? (
        item.icon.tint ? (
          <span
            aria-hidden="true"
            className="size-4 block"
            style={{
              backgroundColor: item.icon.tint,
              WebkitMaskImage: `url(${item.icon.src})`,
              maskImage: `url(${item.icon.src})`,
              WebkitMaskRepeat: "no-repeat",
              maskRepeat: "no-repeat",
              WebkitMaskPosition: "center",
              maskPosition: "center",
              WebkitMaskSize: "contain",
              maskSize: "contain",
            }}
          />
        ) : (
          <img
            src={item.icon.src}
            alt=""
            decoding="async"
            onError={() => setFailed(true)}
            className="size-4 object-contain"
          />
        )
      ) : (
        <FallbackIcon name={item.fallback} />
      )}
    </span>
  );
}

const CATEGORIES: { id: EcoCategory | "all"; label: string }[] = [
  { id: "acp", label: "ACP Agents" },
  { id: "cli", label: "CLI Providers" },
  { id: "http", label: "HTTP & Local APIs" },
  { id: "clients", label: "IDE & Client Connectors" },
  { id: "all", label: "All" },
];

export function EcosystemDirectory() {
  const [cat, setCat] = React.useState<EcoCategory | "all">("acp");
  const [query, setQuery] = React.useState("");
  const [showAllACP, setShowAllACP] = React.useState(false);

  const counts = React.useMemo(() => {
    const map: Record<string, number> = { all: ECOSYSTEM_ITEMS.length };
    for (const item of ECOSYSTEM_ITEMS) {
      map[item.cat] = (map[item.cat] || 0) + 1;
    }
    return map;
  }, []);

  const q = query.trim().toLowerCase();
  const filtered = React.useMemo(() => {
    return ECOSYSTEM_ITEMS.filter((item) => {
      const catOk = q !== "" ? true : cat === "all" || item.cat === cat;
      const textOk =
        q === "" ||
        item.name.toLowerCase().includes(q) ||
        item.meta.toLowerCase().includes(q);
      return catOk && textOk;
    });
  }, [cat, q]);

  const collapsed = q === "" && cat === "acp" && !showAllACP && filtered.length > 16;
  const visible = collapsed ? filtered.slice(0, 16) : filtered;

  return (
    <div className="space-y-4">
      <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
        <Tabs
          value={cat}
          onValueChange={(v) => {
            setCat(v as EcoCategory | "all");
            setQuery("");
          }}
          className="overflow-x-auto"
        >
          <TabsList className="h-auto flex-wrap justify-start gap-1 bg-card border border-border p-1">
            {CATEGORIES.map((c) => (
              <TabsTrigger key={c.id} value={c.id} className="font-mono text-xs px-2.5 py-1.5">
                {c.label}
                <span className="ml-1 text-muted-foreground">{counts[c.id] ?? 0}</span>
              </TabsTrigger>
            ))}
          </TabsList>
        </Tabs>

        <div className="relative w-full md:w-72">
          <Search className="pointer-events-none absolute left-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Filter agents, APIs, editors..."
            aria-label="Filter supported backends and editors"
            className="pl-9 font-mono text-xs bg-card"
          />
        </div>
      </div>

      {visible.length === 0 ? (
        <div className="rounded-xl border border-border bg-card p-8 text-center font-mono text-sm text-muted-foreground">
          No matching backends or connectors for &ldquo;{query}&rdquo;
        </div>
      ) : (
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-2.5">
          {visible.map((item) => (
            <div
              key={`${item.cat}-${item.name}`}
              className="flex items-center gap-3 rounded-xl border border-border bg-card px-3.5 py-3 transition-colors hover:border-border hover:bg-accent/50 min-w-0"
            >
              <ItemIcon item={item} />
              <div className="min-w-0 flex-1">
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate text-sm font-medium text-foreground">
                    {item.name}
                  </span>
                  {(cat === "all" || q !== "") && (
                    <Badge
                      variant={
                        item.cat === "acp"
                          ? "sky"
                          : item.cat === "cli"
                            ? "emerald"
                            : item.cat === "http"
                              ? "amber"
                              : "outline"
                      }
                      className="px-1.5 py-0 text-[10px] font-mono uppercase"
                    >
                      {item.cat}
                    </Badge>
                  )}
                </div>
                <p className="truncate font-mono text-xs text-muted-foreground">
                  {item.meta}
                </p>
              </div>
            </div>
          ))}
        </div>
      )}

      {q === "" && cat === "acp" && filtered.length > 16 && (
        <div>
          <Button
            variant="outline"
            size="sm"
            onClick={() => setShowAllACP((prev) => !prev)}
            className="font-mono text-xs"
          >
            {collapsed ? (
              <>
                <ChevronDown className="size-3.5" />
                Show all {filtered.length} ACP agents
              </>
            ) : (
              <>
                <ChevronUp className="size-3.5" />
                Show top 16
              </>
            )}
          </Button>
        </div>
      )}
    </div>
  );
}
