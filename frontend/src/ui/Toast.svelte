<script lang="ts" module>
  /** トーストの種類。Alert の tone（success / warning / error）に対応する。 */
  export type ToastKind = "success" | "warning" | "error";
</script>

<script lang="ts">
  import type { Snippet } from "svelte";
  import Alert from "./Alert.svelte";

  let {
    tone = "success" as ToastKind,
    class: className = "",
    children,
  }: {
    tone?: ToastKind;
    class?: string;
    children: Snippet;
  } = $props();
</script>

<Alert {tone} class={["items-center shadow-lg", className].filter(Boolean).join(" ")}>
  {@render children()}
</Alert>
