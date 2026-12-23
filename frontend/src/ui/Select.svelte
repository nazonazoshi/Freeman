<script lang="ts">
  import type { Snippet } from "svelte";
  import { SELECT_SIZE_CLASS, type SelectSize } from "./tones";

  let {
    value = $bindable(""),
    name = undefined,
    size = "" as SelectSize | "",
    class: className = "",
    ariaLabel = undefined,
    disabled = false,
    id = undefined,
    dataAttrs = undefined,
    onchange = undefined,
    children,
  }: {
    value?: string;
    name?: string;
    size?: SelectSize | "";
    class?: string;
    ariaLabel?: string;
    disabled?: boolean;
    id?: string;
    dataAttrs?: Record<string, string>;
    onchange?: (e: Event) => void;
    children: Snippet;
  } = $props();

  const classes = $derived(
    ["select", size ? SELECT_SIZE_CLASS[size as SelectSize] : "", className].filter(Boolean).join(" "),
  );
</script>

<select
  bind:value
  {name}
  class={classes}
  aria-label={ariaLabel}
  {disabled}
  {id}
  {...dataAttrs}
  {onchange}
>
  {@render children()}
</select>
