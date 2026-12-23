<script lang="ts" module>
  /** 設定の再読み込み画面の初期データ（Go の optionsConfigDTO に対応）。 */
  export interface ConfigOptionsInitialData {
    changed: boolean;
    locale: "ja" | "en";
    blocked: string;
    notice: string;
    error: string;
    base_path: string;
    csrf_token: string;
  }
</script>

<script lang="ts">
  import { t } from "../../i18n";
  import { errorMessage, OptionsApiError, optionsPost } from "../api";
  import Alert from "../../ui/Alert.svelte";
  import Button from "../../ui/Button.svelte";
  import CardTitle from "../../ui/CardTitle.svelte";
  import Icon from "../../ui/Icon.svelte";
  import OptionsPage from "../../ui/OptionsPage.svelte";
  import Panel from "../../ui/Panel.svelte";
  import Select from "../../ui/Select.svelte";
  import ToastItem from "../../ui/ToastItem.svelte";

  interface ConfigReloadResponse {
    changed: boolean;
    blocked: string;
    notice: string;
  }

  let { data }: { data: ConfigOptionsInitialData } = $props();

  let changed = $state(data.changed);
  let blocked = $state(data.blocked);
  let notice = $state(data.notice);
  let error = $state(data.error);
  let reloading = $state(false);
  let selectedLocale = $state<"ja" | "en">(data.locale === "en" ? "en" : "ja");
  let savingLocale = $state(false);
  let localeError = $state("");

  async function onLocaleSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (savingLocale) return;
    savingLocale = true;
    localeError = "";
    try {
      await optionsPost<{ locale: string }>(
        `${data.base_path}/options/config/locale`,
        data.csrf_token,
        { locale: selectedLocale },
      );
      window.location.reload();
    } catch (err) {
      localeError = errorMessage(err);
    } finally {
      savingLocale = false;
    }
  }

  async function onSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (reloading || blocked) return;
    reloading = true;
    notice = "";
    error = "";
    try {
      const res = await optionsPost<ConfigReloadResponse>(
        `${data.base_path}/options/config`,
        data.csrf_token,
      );
      changed = res.changed;
      blocked = res.blocked;
      notice = res.notice;
    } catch (err) {
      if (err instanceof OptionsApiError && err.status === 409) {
        blocked = err.message;
      } else {
        error = errorMessage(err);
      }
    } finally {
      reloading = false;
    }
  }
</script>

<OptionsPage current="config" title={t("options.page.config")} basePath={data.base_path}>
  {#snippet description()}{t("options.config.description")}{/snippet}
  {#snippet snippet()}
  <ToastItem
    message={error || notice}
    tone={error ? "error" : "success"}
    onclose={() => {
      if (error) error = "";
      else notice = "";
    }}
  />

  {#if blocked}
    <Alert tone="warning"><span>{blocked}</span></Alert>
  {/if}

  <Panel id="config-reload" bodyClass="gap-4">
    <CardTitle class="text-base">{t("options.config.json_title")}</CardTitle>
    {#if changed}
      <Alert tone="warning"><span>{t("options.config.changed")}</span></Alert>
    {:else}
      <p class="text-sm muted">{t("options.config.unchanged")}</p>
    {/if}
    <div class="text-sm">
      <ul class="list-disc space-y-1 pl-5">
        <li>{t("options.config.note_sessions")}</li>
        <li>{t("options.config.note_mcp")}</li>
        <li>{t("options.config.note_fixed")}</li>
        <li>{t("options.config.note_busy")}</li>
      </ul>
    </div>
    <form class="flex flex-col gap-3" onsubmit={onSubmit}>
      <div class="flex justify-end">
        <Button type="submit" tone="primary" size="sm" disabled={!!blocked || reloading}>
          <Icon name="arrows-clockwise" />{reloading ? t("common.reloading") : t("options.config.reload_button")}
        </Button>
      </div>
    </form>
  </Panel>

  <Panel id="config-locale" bodyClass="gap-3">
    <CardTitle class="text-base">{t("options.config.language.title")}</CardTitle>
    <p class="text-sm muted">{t("options.config.language.description")}</p>
    <form class="flex flex-wrap items-center gap-3" onsubmit={onLocaleSubmit}>
      <Select
        bind:value={selectedLocale}
        name="locale"
        ariaLabel={t("options.config.language.title")}
        disabled={savingLocale}
      >
        <option value="ja">{t("options.config.language.ja")}</option>
        <option value="en">{t("options.config.language.en")}</option>
      </Select>
      <Button type="submit" tone="primary" size="sm" disabled={savingLocale}>
        {savingLocale ? t("common.loading") : t("options.config.language.save")}
      </Button>
    </form>
    {#if localeError}
      <Alert tone="error"><span>{localeError}</span></Alert>
    {/if}
  </Panel>
  {/snippet}
</OptionsPage>
