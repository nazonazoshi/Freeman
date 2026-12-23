<script lang="ts">
  import { INPUT_SIZE_CLASS, type InputSize } from "./tones";

  let {
    value = $bindable(""),
    type = "text",
    name = undefined,
    placeholder = undefined,
    size = "" as InputSize | "",
    joinItem = false,
    class: className = "",
    required = false,
    autocomplete = undefined,
    maxlength = undefined,
    min = undefined,
    max = undefined,
    step = undefined,
    ariaLabel = undefined,
    disabled = false,
    id = undefined,
    readonly = false,
    dataAttrs = undefined,
    oninput = undefined,
    onchange = undefined,
  }: {
    value?: string;
    type?: string;
    name?: string;
    placeholder?: string;
    size?: InputSize | "";
    joinItem?: boolean;
    class?: string;
    required?: boolean;
    autocomplete?: string;
    maxlength?: number;
    min?: number | string;
    max?: number | string;
    step?: number | string;
    ariaLabel?: string;
    disabled?: boolean;
    id?: string;
    readonly?: boolean;
    dataAttrs?: Record<string, string>;
    oninput?: (e: Event) => void;
    onchange?: (e: Event) => void;
  } = $props();

  const classes = $derived(
    ["input", size ? INPUT_SIZE_CLASS[size as InputSize] : "", joinItem ? "join-item" : "", className]
      .filter(Boolean)
      .join(" "),
  );
</script>

<input
  bind:value
  {type}
  {name}
  {placeholder}
  class={classes}
  {required}
  autocomplete={autocomplete as never}
  {maxlength}
  {min}
  {max}
  {step}
  aria-label={ariaLabel}
  {disabled}
  {id}
  {readonly}
  {...dataAttrs}
  {oninput}
  {onchange}
/>
