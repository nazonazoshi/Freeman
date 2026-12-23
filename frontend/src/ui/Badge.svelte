<script lang="ts">
  import type { Snippet } from "svelte";
  import {
    BADGE_SIZE_CLASS,
    BADGE_TONE_CLASS,
    BADGE_TONE_PLAIN_CLASS,
    type BadgeSize,
    type BadgeTone,
  } from "./tones";

  let {
    tone = "" as BadgeTone | "",
    size = "" as BadgeSize | "",
    soft = true,
    dataAttrs = undefined,
    class: className = "",
    children,
  }: {
    tone?: BadgeTone | "" | (string & {});
    size?: BadgeSize | "";
    soft?: boolean;
    dataAttrs?: Record<string, string>;
    class?: string;
    children: Snippet;
  } = $props();

  const classes = $derived(
    [
      "badge",
      tone ? (soft ? BADGE_TONE_CLASS[tone as BadgeTone] : BADGE_TONE_PLAIN_CLASS[tone as BadgeTone]) : "",
      size ? BADGE_SIZE_CLASS[size as BadgeSize] : "",
      className,
    ]
      .filter(Boolean)
      .join(" "),
  );
</script>

<span class={classes} {...dataAttrs}>{@render children()}</span>
