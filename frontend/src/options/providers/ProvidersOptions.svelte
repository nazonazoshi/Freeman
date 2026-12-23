<script lang="ts" module>
  import { t } from "../../i18n";
  /** プロバイダ設定画面の初期データ（Go の optionsProvidersDTO に対応）。 */
  export interface ProvidersOptionsInitialData {
    profiles: ProviderProfile[];
    base_path: string;
    csrf_token: string;
  }

  export interface ProviderProfile {
    name: string;
    default_profile: boolean;
    default_model: string;
    api_key_configured: boolean;
    api_key_env: string;
    has_models: boolean;
    notice: { kind: string; message: string } | null;
    models: ProviderModel[];
  }

  export interface ProviderModel {
    id: string;
    name: string;
    disabled: boolean;
    context_tokens_label: string;
  }
</script>

<script lang="ts">
  import { errorMessage, optionsPost } from "../api";
  import Badge from "../../ui/Badge.svelte";
  import Button from "../../ui/Button.svelte";
  import CardTitle from "../../ui/CardTitle.svelte";
  import Checkbox from "../../ui/Checkbox.svelte";
  import Dialog from "../../ui/Dialog.svelte";
  import Field from "../../ui/Field.svelte";
  import Icon from "../../ui/Icon.svelte";
  import Input from "../../ui/Input.svelte";
  import Join from "../../ui/Join.svelte";
  import List from "../../ui/List.svelte";
  import ListRow from "../../ui/ListRow.svelte";
  import OptionsPage from "../../ui/OptionsPage.svelte";
  import Select from "../../ui/Select.svelte";
  import ToastItem from "../../ui/ToastItem.svelte";

  interface ProviderSaveResponse {
    profile: ProviderProfile;
  }

  let { data }: { data: ProvidersOptionsInitialData } = $props();

  let profiles = $state<ProviderProfile[]>(data.profiles);
  // プロファイルごとに検索語・チェック状態・APIキー入力・busy 状態を保持する。
  const filters = $state<Record<string, string>>({});
  const checked = $state<Record<string, boolean>>({});
  const apiKeys = $state<Record<string, string>>({});
  const busy = $state<Record<string, boolean>>({});
  // 折りたたみ状態。API キー未設定のプロバイダは初期状態で閉じる。
  const open = $state<Record<string, boolean>>({});
  // モデル一覧の表示フィルタ（"" = すべて、enabled = 使用中、disabled = 未使用）。
  const modelFilter = $state<Record<string, string>>({});
  // 0 件保存の確認ダイアログ対象プロファイル名。
  let confirmProfile = $state<string | null>(null);
  let confirmOpen = $state(false);
  // 画面共通の固定トースト（プロファイル横断で直近の通知だけを出す）。
  let toast = $state<{ kind: "notice" | "error"; message: string } | null>(null);

  for (const profile of data.profiles) {
    filters[profile.name] = "";
    apiKeys[profile.name] = "";
    busy[profile.name] = false;
    open[profile.name] = profile.api_key_configured;
    modelFilter[profile.name] = "";
    for (const model of profile.models) {
      checked[`${profile.name}\0${model.id}`] = !model.disabled;
    }
  }

  function isVisible(profileName: string, model: ProviderModel): boolean {
    const enabled = !!checked[`${profileName}\0${model.id}`];
    const state = modelFilter[profileName] ?? "";
    if (state === "enabled" && !enabled) return false;
    if (state === "disabled" && enabled) return false;
    const query = (filters[profileName] ?? "").trim().toLowerCase();
    return query === "" || `${model.id} ${model.name}`.toLowerCase().includes(query);
  }

  function visibleCount(profile: ProviderProfile): number {
    return profile.models.filter((model) => isVisible(profile.name, model)).length;
  }

  function checkedCount(profile: ProviderProfile): number {
    return profile.models.filter((model) => checked[`${profile.name}\0${model.id}`]).length;
  }

  function selectedModels(profile: ProviderProfile): string[] {
    return profile.models
      .filter((model) => checked[`${profile.name}\0${model.id}`])
      .map((model) => model.id);
  }

  function setVisibleChecked(profile: ProviderProfile, value: boolean): void {
    for (const model of profile.models) {
      if (isVisible(profile.name, model)) {
        checked[`${profile.name}\0${model.id}`] = value;
      }
    }
  }

  function showToast(kind: "notice" | "error", message: string): void {
    toast = { kind, message };
  }

  function applyProfile(updated: ProviderProfile, syncChecks: boolean): void {
    const idx = profiles.findIndex((p) => p.name === updated.name);
    if (idx >= 0) {
      profiles[idx] = updated;
    }
    if (updated.notice) {
      toast = { kind: updated.notice.kind === "error" ? "error" : "notice", message: updated.notice.message };
    }
    if (syncChecks) {
      const prefix = `${updated.name}\0`;
      for (const key of Object.keys(checked)) {
        if (key.startsWith(prefix)) delete checked[key];
      }
      for (const model of updated.models) {
        checked[`${prefix}${model.id}`] = !model.disabled;
      }
    }
  }

  async function saveAPIKey(profileName: string, action?: "clear"): Promise<void> {
    if (busy[profileName]) return;
    busy[profileName] = true;
    try {
      const body = action === "clear" ? { action: "clear" } : { api_key: apiKeys[profileName] ?? "" };
      const res = await optionsPost<ProviderSaveResponse>(
        `${data.base_path}/options/providers/${encodeURIComponent(profileName)}/api-key`,
        data.csrf_token,
        body,
      );
      apiKeys[profileName] = "";
      applyProfile(res.profile, false);
    } catch (err) {
      showToast("error", errorMessage(err));
    } finally {
      busy[profileName] = false;
    }
  }

  function onAPIKeySubmit(event: SubmitEvent, profileName: string): void {
    event.preventDefault();
    const submitter = event.submitter as HTMLButtonElement | null;
    const action = submitter?.value === "clear" ? "clear" : undefined;
    void saveAPIKey(profileName, action);
  }

  async function performSaveModels(profile: ProviderProfile): Promise<void> {
    const name = profile.name;
    if (busy[name]) return;
    busy[name] = true;
    try {
      const res = await optionsPost<ProviderSaveResponse>(
        `${data.base_path}/options/providers/${encodeURIComponent(name)}/models`,
        data.csrf_token,
        { models: selectedModels(profile) },
      );
      applyProfile(res.profile, true);
    } catch (err) {
      showToast("error", errorMessage(err));
    } finally {
      busy[name] = false;
    }
  }

  function onModelsSubmit(event: SubmitEvent, profile: ProviderProfile): void {
    event.preventDefault();
    if (busy[profile.name]) return;
    if (checkedCount(profile) === 0) {
      confirmProfile = profile.name;
      confirmOpen = true;
      return;
    }
    void performSaveModels(profile);
  }

  function confirmDeleteModels(): void {
    const name = confirmProfile;
    confirmProfile = null;
    confirmOpen = false;
    if (!name) return;
    const target = profiles.find((p) => p.name === name);
    if (target) void performSaveModels(target);
  }

  async function syncModels(profileName: string): Promise<void> {
    if (busy[profileName]) return;
    busy[profileName] = true;
    try {
      const res = await optionsPost<ProviderSaveResponse>(
        `${data.base_path}/options/providers/${encodeURIComponent(profileName)}/sync`,
        data.csrf_token,
      );
      applyProfile(res.profile, true);
    } catch (err) {
      showToast("error", errorMessage(err));
    } finally {
      busy[profileName] = false;
    }
  }
</script>

<OptionsPage current="providers" title={t("options.page.providers")} basePath={data.base_path}>
  {#snippet description()}{t("options.providers.description")}{/snippet}
  {#snippet snippet()}
  <ToastItem
    message={toast?.message ?? ""}
    tone={toast?.kind === "error" ? "error" : "success"}
    onclose={() => (toast = null)}
  />

  {#each profiles as profile (profile.name)}
    <section
      id="provider-{profile.name}"
      class="collapse collapse-arrow rounded-box bg-surface-900"
      data-provider-section=""
      data-provider-name={profile.name}
    >
      <input
        type="checkbox"
        class="min-h-0"
        aria-label={t("options.providers.show_profile_aria", { name: profile.name })}
        data-provider-toggle=""
        bind:checked={open[profile.name]}
      />
      <div class="collapse-title flex flex-wrap items-center gap-2 pe-10">
        <CardTitle class="text-base">{profile.name}</CardTitle>
        {#if profile.default_profile}
          <Badge size="sm">{t("options.providers.badge_default")}</Badge>
        {/if}
        {#if profile.api_key_configured}
          <Badge tone="success" size="sm">{t("options.providers.badge_key_set")}</Badge>
        {:else}
          <Badge tone="warning" size="sm">{t("options.providers.badge_key_unset")}</Badge>
        {/if}
      </div>

      <div class="collapse-content flex flex-col gap-5">
        <form
          class="border-b border-surface-700 pb-5"
          data-provider-api-key-form=""
          onsubmit={(event) => onAPIKeySubmit(event, profile.name)}
        >
        <Field
          label={t("options.providers.api_key_label")}
          forId={`provider-api-key-${profile.name}`}
          hint={`${t("options.providers.api_key_hint")}${profile.api_key_env ? " " + t("options.providers.api_key_env_suffix", { env: profile.api_key_env }) : ""}`}
        >
          <Join class="w-full">
            <Input
              id={`provider-api-key-${profile.name}`}
              type="password"
              name="api_key"
              autocomplete="new-password"
              placeholder={profile.api_key_configured ? t("options.providers.api_key_placeholder_change") : t("options.providers.api_key_placeholder_new")}
              joinItem
              class="w-full"
              bind:value={apiKeys[profile.name]}
            />
            <Button type="submit" joinItem disabled={!!busy[profile.name]}>
              <Icon name="floppy-disk" />{t("options.providers.save")}
            </Button>
            {#if profile.api_key_configured}
              <Button
                type="submit"
                name="action"
                value="clear"
                tone="ghost"
                joinItem
                class="text-error"
                disabled={!!busy[profile.name]}
              >
                <Icon name="trash" />{t("options.providers.delete")}
              </Button>
            {/if}
          </Join>
        </Field>
      </form>

      <form
        class="flex flex-col gap-3"
        data-provider-models-form=""
        data-model-form=""
        onsubmit={(event) => onModelsSubmit(event, profile)}
      >
        {#if profile.has_models}
          <div class="flex flex-wrap items-center gap-2">
            <search class="flex w-full items-center gap-2 sm:w-64">
              <Icon name="magnifying-glass" />
              <Input
                type="search"
                size="sm"
                placeholder={t("options.providers.filter_placeholder")}
                ariaLabel={t("options.providers.filter_aria")}
                autocomplete="off"
                class="min-w-0 flex-1"
                dataAttrs={{ "data-model-filter": "" }}
                bind:value={filters[profile.name]}
              />
            </search>
            <Select
              size="sm"
              ariaLabel={t("options.providers.display_aria")}
              class="w-auto"
              dataAttrs={{ "data-model-enabled-filter": "" }}
              value={modelFilter[profile.name] ?? ""}
              onchange={(event) => (modelFilter[profile.name] = (event.target as HTMLSelectElement).value)}
            >
              <option value="">{t("options.providers.option_all")}</option>
              <option value="enabled">{t("options.providers.option_enabled")}</option>
              <option value="disabled">{t("options.providers.option_disabled")}</option>
            </Select>
            <Button
              type="button"
              tone="ghost"
              size="sm"
              dataAttrs={{ "data-models-all": "" }}
              onclick={() => setVisibleChecked(profile, true)}
            >
              {t("options.providers.select_visible")}
            </Button>
            <Button
              type="button"
              tone="ghost"
              size="sm"
              dataAttrs={{ "data-models-none": "" }}
              onclick={() => setVisibleChecked(profile, false)}
            >
              {t("options.providers.clear_visible")}
            </Button>
            <span class="text-xs muted" data-model-count="">
              {t("options.providers.count_label", {
                checked: checkedCount(profile),
                total: profile.models.length,
                visible: visibleCount(profile),
              })}
            </span>
          </div>

          <List
            panel
            class="max-h-80 scrollbar-gutter-stable overflow-y-auto overscroll-contain"
            dataAttrs={{ "data-model-list": "" }}
          >
            {#each profile.models as model (model.id)}
              <ListRow
                class="items-center py-1"
                dataAttrs={{
                  "data-model-row": "",
                  "data-search": `${model.id} ${model.name}`,
                }}
                hidden={!isVisible(profile.name, model)}
              >
                <label class="flex grow cursor-pointer items-center gap-3">
                  <Checkbox
                    name="models"
                    value={model.id}
                    bind:checked={checked[`${profile.name}\0${model.id}`]}
                  />
                  <span class="min-w-0">
                    <span class="block truncate text-sm">{model.name || model.id}</span>
                    <code class="block truncate text-xs muted">{model.id}</code>
                  </span>
                </label>
                {#if profile.default_profile && model.id === profile.default_model}
                  <Badge tone="primary" size="sm">{t("options.providers.badge_selected_default")}</Badge>
                {/if}
                {#if model.context_tokens_label}
                  <Badge tone="ghost" size="xs">{model.context_tokens_label} tokens</Badge>
                {/if}
              </ListRow>
            {/each}
          </List>
        {:else}
          <p class="rounded-box border border-dashed border-surface-700 p-3 text-sm muted">
            {t("options.providers.models_empty")}
          </p>
        {/if}

        <div class="flex justify-end gap-2">
          <Button
            type="button"
            tone="secondary"
            size="sm"
            disabled={!!busy[profile.name]}
            dataAttrs={{ "data-provider-sync-submit": "" }}
            onclick={() => void syncModels(profile.name)}
          >
            <Icon name="arrows-clockwise" />{t("options.providers.sync_button")}
          </Button>
          {#if profile.has_models}
            <Button
              type="submit"
              tone="primary"
              size="sm"
              disabled={!!busy[profile.name]}
              dataAttrs={{ "data-provider-models-submit": "" }}
            >
              <Icon name="check" />{t("options.providers.save_models")}
            </Button>
          {/if}
        </div>
      </form>
      </div>
    </section>
  {/each}
  {/snippet}
</OptionsPage>

<Dialog
  bind:open={confirmOpen}
  id="provider-models-confirm-dialog"
  title={t("confirm.title")}
  titleId="provider-models-confirm-title"
  describedBy="provider-models-confirm-message"
  onclose={() => (confirmProfile = null)}
>
  <p id="provider-models-confirm-message" class="pt-2 text-sm whitespace-pre-wrap">
    {t("options.providers.confirm_delete_models")}
  </p>
  {#snippet footer()}
    <Button id="provider-models-confirm-ok" tone="error" size="sm" onclick={confirmDeleteModels}>{t("confirm.run")}</Button>
    <Button
      id="provider-models-confirm-cancel"
      tone="ghost"
      size="sm"
      onclick={() => {
        confirmProfile = null;
        confirmOpen = false;
      }}
    >
      {t("confirm.cancel")}
    </Button>
  {/snippet}
</Dialog>
