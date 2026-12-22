import { useSyncExternalStore } from "react";
import { api } from "./api";
import { optionalWarning } from "./optional-error";

export interface Branding {
  name: string;
  logo: string;
}

/** Default system name, used when neither the tenant nor the platform configured one. */
export const DEFAULT_BRAND_NAME = "RAGFlow-X";

interface Envelope<T> {
  code: number;
  data?: T;
}

let brand: Branding = { name: DEFAULT_BRAND_NAME, logo: "" };
const listeners = new Set<() => void>();

function emit() {
  listeners.forEach((l) => l());
}

export function subscribeBranding(listener: () => void) {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function getBranding(): Branding {
  return brand;
}

/** Restores the built-in default branding (used by tests and after logout). */
export function resetBranding() {
  brand = { name: DEFAULT_BRAND_NAME, logo: "" };
  emit();
}

export function setBranding(next: Branding) {
  brand = { name: next.name || DEFAULT_BRAND_NAME, logo: next.logo || "" };
  emit();
}

let inflight: Promise<void> | null = null;

function apply(r: { data: Envelope<Branding> }): boolean {
  if (r.data.code === 0 && r.data.data) {
    setBranding(r.data.data);
    return true;
  }
  return false;
}

/**
 * Loads the effective branding for the signed-in shell. `/branding/public`
 * answers the caller tenant's own brand when the request carries a session
 * token and the platform brand otherwise (doc/414 §5.4), so the shell does not
 * need `branding:read` and must not probe the permission-gated `/branding`
 * endpoint just to be refused for every non-admin role. Concurrent callers
 * (sidebar + brand config page) share one request.
 */
export function loadBranding(): Promise<void> {
  if (inflight) return inflight;
  inflight = api
    .get<Envelope<Branding>>("/branding/public")
    .then((r) => {
      apply(r);
    })
    .catch((error) => {
      optionalWarning(error, "品牌信息加载失败");
    })
    .finally(() => {
      inflight = null;
    });
  return inflight;
}

export function useBranding(): Branding {
  return useSyncExternalStore(subscribeBranding, getBranding);
}
