<script lang="ts" module>
  import { t } from "../../i18n";
  /** API トークン設定画面の初期データ（Go の optionsAPIDTO に対応）。 */
  export interface ApiTokenOptionsInitialData {
    configured: boolean;
    from_env: boolean;
    issued_token: string;
    notice: string;
    base_path: string;
    csrf_token: string;
  }
</script>

<script lang="ts">
  import { errorMessage, optionsPost } from "../api";
  import Alert from "../../ui/Alert.svelte";
  import Badge from "../../ui/Badge.svelte";
  import Button from "../../ui/Button.svelte";
  import CardTitle from "../../ui/CardTitle.svelte";
  import Field from "../../ui/Field.svelte";
  import Icon from "../../ui/Icon.svelte";
  import OptionsPage from "../../ui/OptionsPage.svelte";
  import Panel from "../../ui/Panel.svelte";
  import ToastItem from "../../ui/ToastItem.svelte";

  interface ApiTokenResponse {
    configured: boolean;
    from_env: boolean;
    issued_token: string;
    notice: string;
  }

  let { data }: { data: ApiTokenOptionsInitialData } = $props();

  let configured = $state(data.configured);
  let fromEnv = $state(data.from_env);
  let issuedToken = $state(data.issued_token);
  let notice = $state(data.notice);
  let error = $state("");
  let busy = $state(false);

  async function onIssue(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (busy) return;
    busy = true;
    notice = "";
    error = "";
    try {
      const res = await optionsPost<ApiTokenResponse>(
        `${data.base_path}/options/api/issue`,
        data.csrf_token,
      );
      configured = res.configured;
      fromEnv = res.from_env;
      issuedToken = res.issued_token;
      notice = res.notice;
    } catch (err) {
      error = errorMessage(err);
    } finally {
      busy = false;
    }
  }

  async function onClear(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (busy) return;
    busy = true;
    notice = "";
    error = "";
    try {
      const res = await optionsPost<ApiTokenResponse>(
        `${data.base_path}/options/api/token`,
        data.csrf_token,
        { action: "clear" },
      );
      configured = res.configured;
      fromEnv = res.from_env;
      issuedToken = res.issued_token;
      notice = res.notice;
    } catch (err) {
      error = errorMessage(err);
    } finally {
      busy = false;
    }
  }
</script>

<OptionsPage current="api" title={t("options.page.api")} basePath={data.base_path}>
  {#snippet description()}{t("options.api.description")}{/snippet}
  {#snippet snippet()}
  <ToastItem message={error || notice} tone={error ? "error" : "success"} onclose={() => { error = ""; notice = ""; }} />

  {#if issuedToken}
    <Alert tone="warning" class="flex flex-col items-start gap-2">
      <span>{t("options.api.issued_notice")}</span>
      <code class="w-full min-w-0 break-all select-all">{issuedToken}</code>
    </Alert>
  {/if}

  <Panel id="api-token" bodyClass="gap-5">
    <div class="flex flex-wrap items-center gap-2">
      <CardTitle class="text-base">{t("options.api.section_title")}</CardTitle>
      {#if fromEnv}
        <Badge tone="success" size="sm">{t("options.api.badge_env")}</Badge>
      {:else if configured}
        <Badge tone="success" size="sm">{t("options.api.badge_configured")}</Badge>
      {:else}
        <Badge tone="warning" size="sm">{t("options.api.badge_unconfigured")}</Badge>
      {/if}
    </div>

    {#if fromEnv}
      <p class="text-xs muted">{t("options.api.env_note")}</p>
    {/if}

    {#if !configured && !fromEnv}
      <form class="border-b border-surface-700 pb-5" onsubmit={onIssue}>
        <Field
          label={t("options.api.issue_label")}
          hint={t("options.api.issue_hint")}
        >
          {""}
        </Field>
        <div class="flex justify-end">
          <Button type="submit" tone="primary" size="sm" disabled={busy}>
            <Icon name="gear-six" />{busy ? t("options.api.issuing") : t("options.api.issue_button")}
          </Button>
        </div>
      </form>
    {/if}

    {#if configured && !fromEnv}
      <form class="flex flex-wrap items-center gap-2" onsubmit={onClear}>
        <Button type="submit" tone="ghost" size="sm" class="text-error" disabled={busy}>
          <Icon name="trash" />{busy ? t("options.api.disabling") : t("options.api.clear_button")}
        </Button>
        <span class="text-xs muted">{t("options.api.clear_note")}</span>
      </form>
    {/if}
  </Panel>
  {/snippet}
</OptionsPage>
