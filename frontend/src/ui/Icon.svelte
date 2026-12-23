<script lang="ts">
  import { iconSVG } from "./icons";
  let { name, class: className = "" }: { name: string; class?: string } = $props();
</script>

<span class="icon {className}" aria-hidden="true">{@html iconSVG(name)}</span>
