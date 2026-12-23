<script lang="ts" module>
  import { t } from "../../i18n";
  /** MCP サーバ設定画面の初期データ（Go の optionsMCPDTO に対応）。 */
  export interface McpOptionsInitialData {
    notice: string;
    mcp: McpSection | null;
    base_path: string;
    csrf_token: string;
  }

  export interface McpCounts {
    published: number;
    cached: number;
    dropped: number;
  }

  export interface McpServer {
    name: string;
    transport: string;
    target: string;
    enabled: boolean;
    state_label: string;
    state_tone: string;
    cached_tools: number;
    published_tools: number;
    cached: boolean;
    stale: boolean;
    last_error: string;
    pending_restart: boolean;
    enabled_action: string;
  }

  export interface McpRefresh {
    at_label: string;
    lines: string[];
  }

  export interface McpSection {
    servers: McpServer[];
    counts: McpCounts;
    max_tools: number;
    config_changed: boolean;
    error: string;
    last_refresh: McpRefresh | null;
    always_public_tools: number;
  }
</script>

<script lang="ts">
  import { errorMessage, optionsGet, optionsPost } from "../api";
  import Alert from "../../ui/Alert.svelte";
  import Badge from "../../ui/Badge.svelte";
  import Button from "../../ui/Button.svelte";
  import CardTitle from "../../ui/CardTitle.svelte";
  import Icon from "../../ui/Icon.svelte";
  import OptionsPage from "../../ui/OptionsPage.svelte";
  import Panel from "../../ui/Panel.svelte";
  import Table from "../../ui/Table.svelte";
  import ToastItem from "../../ui/ToastItem.svelte";

  interface McpResponse {
    notice: string;
    mcp: McpSection | null;
  }

  let { data }: { data: McpOptionsInitialData } = $props();

  let notice = $state(data.notice);
  let error = $state("");
  let mcp = $state<McpSection | null>(data.mcp);
  let refreshing = $state(false);
  let togglingName = $state<string | null>(null);

  async function onToggle(event: SubmitEvent, server: McpServer): Promise<void> {
    event.preventDefault();
    if (refreshing || togglingName !== null) return;
    togglingName = server.name;
    notice = "";
    error = "";
    try {
      const res = await optionsPost<McpResponse>(
        `${data.base_path}${server.enabled_action}`,
        data.csrf_token,
        { enabled: !server.enabled },
      );
      notice = res.notice;
      mcp = res.mcp;
    } catch (err) {
      error = errorMessage(err);
    } finally {
      togglingName = null;
    }
  }

  async function onRefreshSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (refreshing || togglingName !== null) return;
    refreshing = true;
    notice = "";
    error = "";
    try {
      const res = await optionsPost<McpResponse>(
        `${data.base_path}/options/mcp/refresh`,
        data.csrf_token,
      );
      notice = res.notice;
      mcp = res.mcp;
    } catch (err) {
      error = errorMessage(err);
      // 失敗時にもサーバ側の last_refresh / last_error を同期する。
      try {
        const latest = await optionsGet<McpOptionsInitialData>(`${data.base_path}/options/mcp`);
        mcp = latest.mcp;
      } catch {
        // 再取得失敗時は元のエラー表示を維持する。
      }
    } finally {
      refreshing = false;
    }
  }
</script>

<OptionsPage current="mcp" title={t("options.page.mcp")} basePath={data.base_path}>
  {#snippet snippet()}
  <ToastItem message={error || notice} tone={error ? "error" : "success"} onclose={() => { error = ""; notice = ""; }} />

  {#if mcp}
    <Panel id="mcp" bodyClass="gap-4">
      <div class="flex flex-wrap items-center gap-2">
        <CardTitle class="text-base">{t("options.mcp.section_title")}</CardTitle>
        <Badge tone="ghost" size="sm">{`${mcp.always_public_tools ? `${t("options.mcp.always_public", { count: mcp.always_public_tools })} / ` : ""}${t("options.mcp.badge_counts", { published: mcp.counts.published, cached: mcp.counts.cached })}`}</Badge>
      </div>
      <p class="text-sm muted">{t("options.mcp.description")}</p>
      <p class="text-xs muted">{t("options.mcp.description_counts")}</p>
      {#if mcp.config_changed}
        <Alert tone="warning"><span>{t("options.mcp.config_changed")}</span></Alert>
      {/if}
      {#if mcp.error}
        <Alert tone="error"><span>{mcp.error}</span></Alert>
      {/if}
      {#if mcp.counts.dropped > 0}
        <Alert tone="warning"><span>{t("options.mcp.max_tools_exceeded", { max: mcp.max_tools, dropped: mcp.counts.dropped })}</span></Alert>
      {/if}
      {#if mcp.servers.length > 0}
        <div class="overflow-x-auto">
          <Table caption={t("options.mcp.table_caption")}>
            <thead>
              <tr><th scope="col">{t("options.mcp.col_server")}</th><th scope="col">{t("options.mcp.col_state")}</th><th scope="col">{t("options.mcp.col_tools")}</th><th scope="col">{t("options.mcp.col_last_error")}</th><th scope="col">{t("options.mcp.col_enabled")}</th></tr>
            </thead>
            <tbody>
              {#each mcp.servers as server (server.name)}
                <tr>
                  <th scope="row" class="font-normal">
                    <span class="font-mono font-semibold">{server.name}</span>
                    {#if server.target}<code class="mt-1 block max-w-xs truncate text-xs muted">{server.target}</code>{/if}
                    <div class="mt-1 flex flex-wrap gap-1">
                      <Badge tone="ghost" size="xs">{server.transport}</Badge>
                      {#if server.stale}<Badge tone="warning" size="xs">{t("options.mcp.badge_stale")}</Badge>{/if}
                      {#if server.pending_restart}<Badge tone="warning" size="xs">{t("options.mcp.badge_pending")}</Badge>{/if}
                    </div>
                  </th>
                  <td><Badge tone={server.state_tone} size="sm">{server.state_label}</Badge></td>
                  <td class="tabular-nums">{#if server.cached}{server.published_tools}{#if server.published_tools !== server.cached_tools}{` / ${server.cached_tools}`}{/if}{:else}—{/if}</td>
                  <td class="max-w-xs truncate text-xs">{#if server.last_error}<span class="text-error">{server.last_error}</span>{:else}<span class="muted">—</span>{/if}</td>
                  <td>
                    <form class="flex items-center gap-1" onsubmit={(event) => void onToggle(event, server)}>
                      <Button type="submit" tone="ghost" size="xs" disabled={refreshing || togglingName !== null}>
                        {#if togglingName === server.name}{t("common.updating")}{:else if server.enabled}{t("options.mcp.disable")}{:else}{t("options.mcp.enable")}{/if}
                      </Button>
                    </form>
                    <span class="text-xs muted">{#if server.enabled}{t("options.mcp.enabled")}{:else}{t("options.mcp.disabled")}{/if}</span>
                  </td>
                </tr>
              {/each}
            </tbody>
          </Table>
        </div>
      {:else}
        <p class="rounded-box border border-dashed border-surface-700 p-3 text-sm muted">{t("options.mcp.no_servers")}</p>
      {/if}
      {#if mcp.last_refresh}
        <div class="rounded-box border border-surface-700 p-3 text-xs">
          <p class="font-semibold">{t("options.mcp.last_refresh_title", { at: mcp.last_refresh.at_label })}</p>
          <ul class="mt-1 list-disc pl-4">
            {#each mcp.last_refresh.lines as line (line)}
              <li>{line}</li>
            {/each}
          </ul>
        </div>
      {/if}

      <form class="flex flex-wrap items-center gap-2" onsubmit={onRefreshSubmit}>
        <Button type="submit" tone="primary" size="sm" disabled={refreshing || togglingName !== null}>
          <Icon name="arrows-clockwise" />{#if refreshing}{t("common.updating")}{:else}{t("options.mcp.refresh_button")}{/if}
        </Button>
        <span class="text-xs muted">{t("options.mcp.refresh_hint")}</span>
      </form>

      <details class="rounded-box border border-warning border-dashed p-3 text-xs">
        <summary class="cursor-pointer font-semibold">{t("options.mcp.warning_summary")}</summary>
        <p class="mt-2">{t("options.mcp.warning_before")}<strong>{t("options.mcp.warning_auto")}</strong>{t("options.mcp.warning_after1")}<code>command</code>{t("options.mcp.warning_after2")}</p>
      </details>
    </Panel>
  {/if}
  {/snippet}
</OptionsPage>
