<script lang="ts">
  import type { Snippet } from "svelte";
  import { ALERT_TONE_CLASS, type AlertTone } from "./tones";

  let {
    tone = "success" as AlertTone,
    dataAttrs = undefined,
    class: className = "",
    children,
  }: {
    tone?: AlertTone;
    dataAttrs?: Record<string, string>;
    class?: string;
    children: Snippet;
  } = $props();

  const classes = $derived(
    ["alert", ALERT_TONE_CLASS[tone], className].filter(Boolean).join(" "),
  );
</script>

<div role="alert" class={classes} {...dataAttrs}>{@render children()}</div>
