<script lang="ts">
  import type { Snippet } from "svelte";
  import {
    BUTTON_SIZE_CLASS,
    BUTTON_TONE_CLASS,
    type ButtonSize,
    type ButtonTone,
  } from "./tones";

  let {
    id = undefined,
    type = "button",
    tone = "" as ButtonTone | "",
    size = "" as ButtonSize | "",
    square = false,
    joinItem = false,
    disabled = false,
    form = undefined,
    name = undefined,
    value = undefined,
    title = undefined,
    ariaLabel = undefined,
    ariaDisabled = undefined,
    ariaHaspopup = undefined,
    ariaControls = undefined,
    dataAttrs = undefined,
    class: className = "",
    onclick = undefined,
    children = undefined,
  }: {
    id?: string;
    type?: string;
    tone?: ButtonTone | "";
    size?: ButtonSize | "";
    square?: boolean;
    joinItem?: boolean;
    disabled?: boolean;
    form?: string;
    name?: string;
    value?: string;
    title?: string;
    ariaLabel?: string;
    ariaDisabled?: boolean;
    ariaHaspopup?: "dialog" | "menu" | boolean | "grid" | "listbox" | "tree";
    ariaControls?: string;
    dataAttrs?: Record<string, string>;
    class?: string;
    onclick?: (e: MouseEvent) => void;
    children?: Snippet;
  } = $props();

  const classes = $derived(
    [
      "btn",
      tone ? BUTTON_TONE_CLASS[tone as ButtonTone] : "",
      size ? BUTTON_SIZE_CLASS[size as ButtonSize] : "",
      square ? "btn-square" : "",
      joinItem ? "join-item" : "",
      className,
    ]
      .filter(Boolean)
      .join(" "),
  );
</script>

<button
  {id}
  type={type as "button" | "submit" | "reset"}
  class={classes}
  {disabled}
  {form}
  {name}
  {value}
  {title}
  aria-label={ariaLabel}
  aria-disabled={ariaDisabled}
  aria-haspopup={ariaHaspopup}
  aria-controls={ariaControls}
  {...dataAttrs}
  {onclick}
>
  {#if children}{@render children()}{/if}
</button>
