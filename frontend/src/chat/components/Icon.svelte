<script lang="ts">
  import { iconSVG } from "../icons";
  let { name }: { name: string } = $props();
</script>

<span class="icon" aria-hidden="true">{@html iconSVG(name)}</span>
