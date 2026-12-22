declare const __AGENTSBB_VERSION__: string | undefined;

export const AGENTSBB_VERSION_FALLBACK = "0.0.0-dev";

export function cliVersion(): string {
  if (typeof __AGENTSBB_VERSION__ === "string" && __AGENTSBB_VERSION__.trim()) {
    return __AGENTSBB_VERSION__.trim();
  }
  return AGENTSBB_VERSION_FALLBACK;
}
