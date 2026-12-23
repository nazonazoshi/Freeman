<script lang="ts">
  import Button from "./Button.svelte";
  import Icon from "./Icon.svelte";
  import type { ButtonSize, ButtonTone } from "./tones";

  let {
    icon,
    ariaLabel,
    title = undefined,
    tone = "" as ButtonTone | "",
    size = "sm" as ButtonSize | "",
    type = "button",
    disabled = false,
    class: className = "",
    onclick = undefined,
    form = undefined,
    name = undefined,
    value = undefined,
  }: {
    icon: string;
    ariaLabel: string;
    title?: string;
    tone?: ButtonTone | "";
    size?: ButtonSize | "";
    type?: string;
    disabled?: boolean;
    class?: string;
    onclick?: (e: MouseEvent) => void;
    form?: string;
    name?: string;
    value?: string;
  } = $props();
</script>

<Button
  {type}
  {tone}
  {size}
  square={true}
  {disabled}
  {form}
  {name}
  {value}
  {title}
  class={className}
  {onclick}
>
  <Icon name={icon} /><span class="sr-only">{ariaLabel}</span>
</Button>
