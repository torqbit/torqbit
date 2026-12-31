import type { IconName } from "./icons.tsx";

/** The areas rules belong to, with the colour of their tile. */
export const areas: { id: string; name: string; icon: IconName; tile: string; dot: string }[] = [
  { id: "cloud", name: "Cloud", icon: "cloud", tile: "bg-sky-500", dot: "bg-sky-400" },
  { id: "ai", name: "AI", icon: "ai", tile: "bg-violet-500", dot: "bg-violet-400" },
];

export function areaName(id: string): string {
  return areas.find((a) => a.id === id)?.name ?? id;
}
