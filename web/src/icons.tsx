import { cn } from "cn";
import type { ReactNode } from "react";
import mark from "./assets/torqbit-mark.webp";

// Drawn for this interface on a 20 px grid, so that no icon package is needed.
const shapes = {
  inbox: <><path d="M2.75 11h4l1.25 2.25h4L13.25 11h4" /><path d="M5 3.75h10l2.25 7.25v3.75a1.5 1.5 0 0 1-1.5 1.5H4.25a1.5 1.5 0 0 1-1.5-1.5V11z" /></>,
  vm: <><rect x="2.75" y="3.25" width="14.5" height="5.75" rx="1.5" /><rect x="2.75" y="11" width="14.5" height="5.75" rx="1.5" /><path d="M5.75 6.125h.01M5.75 13.875h.01M11 6.125h3.25M11 13.875h3.25" /></>,
  volume: <><path d="M5.4 4h9.2l2.65 6.5v4a1.5 1.5 0 0 1-1.5 1.5H4.25a1.5 1.5 0 0 1-1.5-1.5v-4z" /><path d="M2.75 10.5h14.5M5.75 13.25h.01M8.5 13.25h.01" /></>,
  database: <><ellipse cx="10" cy="4.75" rx="6.25" ry="2.25" /><path d="M3.75 4.75v10.5c0 1.25 2.8 2.25 6.25 2.25s6.25-1 6.25-2.25V4.75" /><path d="M3.75 10c0 1.25 2.8 2.25 6.25 2.25s6.25-1 6.25-2.25" /></>,
  ai: <><rect x="5" y="5" width="10" height="10" rx="1.75" /><rect x="8" y="8" width="4" height="4" rx=".75" /><path d="M8 5V2.5M12 5V2.5M8 17.5V15M12 17.5V15M5 8H2.5M5 12H2.5M17.5 8H15M17.5 12H15" /></>,
  shield: <><path d="M10 2.5 16 4.75v4.5c0 3.9-2.5 6.9-6 8.25-3.5-1.35-6-4.35-6-8.25v-4.5z" /><path d="m7.4 9.9 1.9 1.9 3.5-3.7" /></>,
  plug: <><path d="M7.25 2.5v4M12.75 2.5v4M4.75 6.5h10.5v2.75a5.25 5.25 0 0 1-10.5 0zM10 14.5v3" /></>,
  rules: <><path d="M2.75 5.75h7M14.25 5.75h3M2.75 14.25h3M10.25 14.25h7" /><circle cx="12" cy="5.75" r="2.25" /><circle cx="8" cy="14.25" r="2.25" /></>,
  key: <><circle cx="6.75" cy="13.25" r="3.75" /><path d="m9.5 10.5 7.25-7.25M13.25 6.75l2.5 2.5" /></>,
  cloud: <path d="M6 15.75a3.5 3.5 0 0 1-.45-6.97 4.75 4.75 0 0 1 9.1-.8A3.9 3.9 0 0 1 14 15.75z" />,
  signout: <><path d="M8 16.75H4.75a1.5 1.5 0 0 1-1.5-1.5V4.75a1.5 1.5 0 0 1 1.5-1.5H8M13 13.5l3.5-3.5L13 6.5M16.5 10H7.75" /></>,
  menu: <path d="M3 6h14M3 10h14M3 14h14" />,
  close: <path d="m5 5 10 10M15 5 5 15" />,
  down: <path d="m6 8 4 4 4-4" />,
  left: <path d="m12 6-4 4 4 4" />,
  right: <path d="m8 6 4 4-4 4" />,
  play: <path d="M8 7v6l4.5-3z" fill="currentColor" />,
  show: <><path d="M2.5 10s2.75-5 7.5-5 7.5 5 7.5 5-2.75 5-7.5 5-7.5-5-7.5-5z" /><circle cx="10" cy="10" r="2.25" /></>,
  hide: <><path d="M2.5 10s2.75-5 7.5-5 7.5 5 7.5 5-2.75 5-7.5 5-7.5-5-7.5-5z" /><circle cx="10" cy="10" r="2.25" /><path d="m4 16 12-12" /></>,
} satisfies Record<string, ReactNode>;

export type IconName = keyof typeof shapes;

/** Decorative: always place it next to text or in a labelled button. */
export function Icon({ name, className }: { name: IconName; className?: string }) {
  return (
    <svg className={cn("size-4 shrink-0", className)} viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      {shapes[name]}
    </svg>
  );
}

/** The mark from torqbit.com. Decorative, like the icons. */
export function Logo({ className }: { className?: string }) {
  return <img src={mark} alt="" className={cn("size-5.5 shrink-0", className)} />;
}

const kinds: Record<string, IconName> = { vm: "vm", volume: "volume", database: "database", "ai-usage": "ai", "ai-model": "ai", "ai-key": "key", "blob-container": "volume" };

export function Tile({ icon }: { icon: IconName }) {
  return (
    <span className="grid size-9 shrink-0 place-items-center rounded-md bg-muted text-muted-foreground ring-1 ring-border ring-inset">
      <Icon name={icon} />
    </span>
  );
}

export function kindIcon(kind: string): IconName {
  return kinds[kind] ?? "cloud";
}

export function KindIcon({ kind }: { kind: string }) {
  return <Tile icon={kindIcon(kind)} />;
}

// Simplified marks of the clouds, drawn here so that nothing loads from other servers.
const logos: Record<string, { name: string; art: ReactNode }> = {
  aws: {
    name: "AWS",
    art: (
      <>
        <text x="12" y="11.5" textAnchor="middle" fontFamily="Arial, sans-serif" fontSize="9.5" fontWeight="700" fill="#232f3e">aws</text>
        <path d="M3.5 15c5 3.2 12 3.2 17 0" stroke="#f90" strokeWidth="2" strokeLinecap="round" fill="none" />
        <path d="M17.6 13.6h3.2v3.1" stroke="#f90" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" fill="none" />
      </>
    ),
  },
  gcp: {
    name: "Google Cloud",
    art: (
      <g strokeWidth="2.6" strokeLinecap="round" fill="none">
        <path d="M7.4 11a5 5 0 0 1 9.3-2.3" stroke="#ea4335" />
        <path d="M16.7 8.7A4.2 4.2 0 0 1 16.8 17" stroke="#4285f4" />
        <path d="M16.8 17H8.4" stroke="#34a853" />
        <path d="M8.4 17a3 3 0 0 1-1-5.9" stroke="#fbbc05" />
      </g>
    ),
  },
  azure: {
    name: "Azure",
    art: (
      <>
        <path d="M9.6 3.5h4.6L8 20.5H3.2z" fill="#0062ad" />
        <path d="M15.4 8.4 20.8 20.5H9.4l6.5-1.6-3.3-4z" fill="#1490df" />
      </>
    ),
  },
};

/** The logo of a cloud, or null for other sources. Decorative. */
export function SourceLogo({ source, className }: { source: string; className?: string }) {
  const logo = logos[source];
  if (!logo) return null;
  return (
    <svg className={cn("size-4 shrink-0", className)} viewBox="0 0 24 24" aria-hidden="true">
      {logo.art}
    </svg>
  );
}

export function hasLogo(source: string): boolean {
  return source in logos;
}
