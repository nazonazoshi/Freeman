<script lang="ts">
  import { CHECKBOX_SIZE_CLASS, type CheckboxSize } from "./tones";

  let {
    checked = $bindable(false),
    name = undefined,
    value = undefined,
    disabled = false,
    size = "sm" as CheckboxSize | "",
    class: className = "",
    ariaLabel = undefined,
    dataAttrs = undefined,
    onchange = undefined,
  }: {
    checked?: boolean;
    name?: string;
    value?: string;
    disabled?: boolean;
    size?: CheckboxSize | "";
    class?: string;
    ariaLabel?: string;
    dataAttrs?: Record<string, string>;
    onchange?: (e: Event) => void;
  } = $props();

  const classes = $derived(
    ["checkbox", size ? CHECKBOX_SIZE_CLASS[size as CheckboxSize] : "", className].filter(Boolean).join(" "),
  );
</script>

<input
  type="checkbox"
  bind:checked
  {name}
  {value}
  {disabled}
  class={classes}
  aria-label={ariaLabel}
  {...dataAttrs}
  {onchange}
/>
