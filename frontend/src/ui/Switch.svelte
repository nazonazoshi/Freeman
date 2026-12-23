<script lang="ts">
  import { TOGGLE_SIZE_CLASS } from "./tones";

  let {
    checked = $bindable(false),
    name = undefined,
    disabled = false,
    size = "" as "sm" | "",
    class: className = "",
    ariaLabel = undefined,
    onchange = undefined,
  }: {
    checked?: boolean;
    name?: string;
    disabled?: boolean;
    size?: "sm" | "";
    class?: string;
    ariaLabel?: string;
    onchange?: (e: Event) => void;
  } = $props();

  const classes = $derived(
    ["toggle", size ? TOGGLE_SIZE_CLASS[size] : "", className].filter(Boolean).join(" "),
  );
</script>

<input
  type="checkbox"
  bind:checked
  {name}
  {disabled}
  class={classes}
  aria-label={ariaLabel}
  {onchange}
/>
