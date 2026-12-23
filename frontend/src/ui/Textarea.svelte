<script lang="ts">
  let {
    value = $bindable(""),
    name = undefined,
    rows = undefined,
    placeholder = undefined,
    class: className = "",
    id = undefined,
    ariaLabel = undefined,
    oninput = undefined,
  }: {
    value?: string;
    name?: string;
    rows?: number;
    placeholder?: string;
    class?: string;
    id?: string;
    ariaLabel?: string;
    oninput?: (e: Event) => void;
  } = $props();

  const classes = $derived(["textarea", className].filter(Boolean).join(" "));
</script>

<textarea
  bind:value
  {name}
  {rows}
  {placeholder}
  class={classes}
  {id}
  aria-label={ariaLabel}
  {oninput}
></textarea>
