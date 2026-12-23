import { mount } from "svelte";
import type { Component } from "svelte";

/** <script type="application/json" id="initial-data"> を読み、失敗時は null を返す。 */
export function readInitialData<T>(id = "initial-data"): T | null {
  const script = document.getElementById(id);
  if (!script) return null;
  try {
    return JSON.parse(script.textContent || "") as T;
  } catch {
    return null;
  }
}

/**
 * root 要素の中身を空にして Svelte コンポーネントを mount する。
 * root が無ければ何もせず false を返す。
 */
export function mountIsland(
  rootId: string,
  component: unknown,
  props: Record<string, unknown>,
): boolean {
  const root = document.getElementById(rootId);
  if (!root) return false;
  root.replaceChildren();
  mount(component as Component<Record<string, unknown>>, { target: root, props });
  return true;
}
