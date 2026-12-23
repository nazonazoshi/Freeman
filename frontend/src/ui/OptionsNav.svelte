<script lang="ts">
  import { t } from "../i18n";

  let {
    current,
    basePath = "",
  }: {
    current: string;
    basePath?: string;
  } = $props();

  const links = [
    { key: "prompt", href: "/options/prompt", label: t("options.nav.prompt") },
    { key: "agent", href: "/options/agent", label: t("options.nav.agent") },
    { key: "providers", href: "/options/providers", label: t("options.nav.providers") },
    { key: "mcp", href: "/options/mcp", label: t("options.nav.mcp") },
    { key: "subagent", href: "/options/subagent", label: t("options.nav.subagent") },
    { key: "config", href: "/options/config", label: t("options.nav.config") },
    { key: "api", href: "/options/api", label: t("options.nav.api") },
    { key: "maintenance", href: "/options/maintenance", label: t("options.nav.maintenance") },
  ];
</script>

<nav aria-label={t("options.nav.aria")}>
  <ul class="menu menu-horizontal flex-wrap gap-1 rounded-box bg-surface-900 p-2 lg:menu-vertical lg:flex-nowrap">
    {#each links as link (link.key)}
      <li>
        <a
          href="{basePath}{link.href}"
          class={current === link.key ? "menu-active" : undefined}
          aria-current={current === link.key ? "page" : undefined}
        >
          {link.label}
        </a>
      </li>
    {/each}
  </ul>
</nav>
