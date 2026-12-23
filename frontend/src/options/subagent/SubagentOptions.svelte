<script lang="ts" module>
  import { t } from "../../i18n";
  /** サブエージェント設定画面の初期データ（Go の optionsSubagentDTO に対応）。 */
  export interface SubagentOptionsInitialData {
    max_duration_m: number;
    presets: SubagentPreset[];
    groups: SubagentModelGroup[];
    notice: string;
    error: string;
    base_path: string;
    csrf_token: string;
  }

  export interface SubagentPreset {
    name: string;
    description: string;
    provider: string;
    model: string;
    reasoning_effort: string;
    reasoning_levels: string[];
    invalid_selection: boolean;
    stale_reasoning_effort: boolean;
  }

  export interface SubagentModelGroup {
    provider: string;
    options: SubagentModelOption[];
  }

  export interface SubagentModelOption {
    index: number;
    provider: string;
    model: string;
    reasoning_levels: string[];
  }
</script>

<script lang="ts">
  import { tick } from "svelte";
  import { errorMessage, optionsPost } from "../api";
  import Button from "../../ui/Button.svelte";
  import CardTitle from "../../ui/CardTitle.svelte";
  import Field from "../../ui/Field.svelte";
  import Icon from "../../ui/Icon.svelte";
  import Input from "../../ui/Input.svelte";
  import OptionsPage from "../../ui/OptionsPage.svelte";
  import Panel from "../../ui/Panel.svelte";
  import Select from "../../ui/Select.svelte";
  import ToastItem from "../../ui/ToastItem.svelte";

  interface SubagentSaveResponse {
    max_duration_m: number;
    presets: SubagentPreset[];
    groups: SubagentModelGroup[];
    notice: string;
  }

  interface SubagentMaxDurationResponse {
    max_duration_m: number;
    notice: string;
  }

  let { data }: { data: SubagentOptionsInitialData } = $props();

  let maxDurationValue = $state(String(data.max_duration_m));
  let savingDuration = $state(false);

  // 画面編集用の行。DTO のプリセットを複製し、select 用の model_index と
  // 行の安定キー（_id）を足す。JSON 保存時は provider / model を直接送る。
  interface PresetRow extends SubagentPreset {
    model_index: string;
    _id: number;
  }

  let nextId = 0;
  let groups = $state<SubagentModelGroup[]>(data.groups);
  let notice = $state(data.notice);
  let error = $state(data.error);
  let saving = $state(false);

  function selectedModelIndex(preset: SubagentPreset, available: SubagentModelGroup[]): string {
    if (preset.invalid_selection) return "";
    for (const group of available) {
      for (const option of group.options) {
        if (option.provider === preset.provider && option.model === preset.model) {
          return String(option.index);
        }
      }
    }
    return "";
  }

  function toRows(presets: SubagentPreset[], available: SubagentModelGroup[]): PresetRow[] {
    return presets.map((preset) => ({
      ...preset,
      reasoning_levels: [...preset.reasoning_levels],
      model_index: selectedModelIndex(preset, available),
      _id: nextId++,
    }));
  }

  function emptyRow(): PresetRow {
    return {
      _id: nextId++,
      name: "",
      description: "",
      provider: "",
      model: "",
      reasoning_effort: "",
      reasoning_levels: [],
      invalid_selection: false,
      stale_reasoning_effort: false,
      model_index: "",
    };
  }

  let rows = $state<PresetRow[]>(toRows(data.presets, data.groups));

  // モデル変更時に Thinking Level の選択肢をそのモデルのものへ差し替える。
  // 現在の選択が含まれなければ空（親を引き継ぐ）へ戻す。
  function onModelChange(row: PresetRow, value: string): void {
    row.model_index = value;
    let levels: string[] = [];
    let selected: SubagentModelOption | undefined;
    if (value !== "") {
      for (const group of groups) {
        const found = group.options.find((option) => String(option.index) === value);
        if (found) {
          selected = found;
          levels = found.reasoning_levels;
          break;
        }
      }
    }
    row.provider = selected?.provider ?? "";
    row.model = selected?.model ?? "";
    row.invalid_selection = false;
    row.stale_reasoning_effort = false;
    row.reasoning_levels = [...levels];
    if (!levels.includes(row.reasoning_effort)) {
      row.reasoning_effort = "";
    }
  }

  async function addRow(): Promise<void> {
    rows.push(emptyRow());
    await tick();
    const names = document.querySelectorAll<HTMLInputElement>(
      '[data-preset-row] input[name="name"]',
    );
    names[names.length - 1]?.focus();
  }

  function removeRow(id: number): void {
    rows = rows.filter((row) => row._id !== id);
  }

  async function onSubmitDuration(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (savingDuration) return;
    notice = "";
    error = "";

    const trimmed = String(maxDurationValue ?? "").trim();
    if (!/^\d+$/.test(trimmed)) {
      error = t("options.agent.error.invalid_integer");
      return;
    }
    const minutes = Number.parseInt(trimmed, 10);
    if (minutes > 10080) {
      error = t("options.agent.error.range");
      return;
    }

    savingDuration = true;
    try {
      const res = await optionsPost<SubagentMaxDurationResponse>(
        `${data.base_path}/options/subagent/max-duration`,
        data.csrf_token,
        { max_duration_m: minutes },
      );
      maxDurationValue = String(res.max_duration_m);
      notice = res.notice;
    } catch (err) {
      error = errorMessage(err);
    } finally {
      savingDuration = false;
    }
  }

  async function onSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (saving) return;
    saving = true;
    notice = "";
    error = "";
    try {
      const payload = {
        presets: rows.map((row) => ({
          name: row.name,
          provider: row.provider,
          model: row.model,
          reasoning_effort: row.stale_reasoning_effort ? "" : row.reasoning_effort,
          description: row.description,
        })),
      };
      const res = await optionsPost<SubagentSaveResponse>(
        `${data.base_path}/options/subagent`,
        data.csrf_token,
        payload,
      );
      maxDurationValue = String(res.max_duration_m);
      groups = res.groups;
      rows = toRows(res.presets, res.groups);
      notice = res.notice;
    } catch (err) {
      error = errorMessage(err);
    } finally {
      saving = false;
    }
  }
</script>

<OptionsPage current="subagent" title={t("options.subagent.title")} basePath={data.base_path}>
  {#snippet description()}
      {t("options.subagent.description")}
    {/snippet}
  {#snippet snippet()}
  <ToastItem message={error || notice} tone={error ? "error" : "success"} onclose={() => { error = ""; notice = ""; }} />

  <Panel id="subagent-presets" bodyClass="gap-4">
    <CardTitle class="text-base">{t("options.subagent.presets_title")}</CardTitle>
    <p class="text-sm muted">
      {t("options.subagent.presets_help")}
    </p>
    <p class="text-xs muted">{t("options.subagent.presets_effect")}</p>

    {#if groups.length === 0}
      <p
        class="rounded-box border border-dashed border-surface-700 p-3 text-sm muted"
        data-preset-empty=""
      >
        {t("options.subagent.no_models")}
      </p>
    {/if}

    <form data-preset-form="" class="flex flex-col gap-4" onsubmit={onSubmit}>
      <div class="flex flex-col gap-3" data-preset-rows="">
        {#each rows as row (row._id)}
          <div class="rounded-box border border-surface-700 p-3 flex flex-col gap-2" data-preset-row="">
            <div class="flex flex-col gap-2 sm:flex-row">
              <label class="flex min-w-0 flex-1 flex-col gap-1">
                <span class="text-xs">{t("options.subagent.name")}</span>
                <Input
                  type="text"
                  name="name"
                  maxlength={40}
                  placeholder={t("options.subagent.name_placeholder")}
                  size="sm"
                  class="w-full"
                  bind:value={row.name}
                />
              </label>
              <label class="flex min-w-0 flex-[2] flex-col gap-1">
                <span class="text-xs">{t("options.subagent.model")}</span>
                <Select
                  name="model_index"
                  size="sm"
                  class="w-full"
                  bind:value={row.model_index}
                  onchange={(event) =>
                    onModelChange(row, (event.currentTarget as HTMLSelectElement).value)}
                >
                  <option value="">
                    {row.invalid_selection
                      ? t("options.subagent.invalid_model_option", { provider: row.provider, model: row.model })
                      : t("options.subagent.select_placeholder")}
                  </option>
                  {#each groups as group (group.provider)}
                    <optgroup label={group.provider}>
                      {#each group.options as option (option.index)}
                        <option
                          value={String(option.index)}
                          data-reasoning-levels={option.reasoning_levels.join(" ")}
                        >
                          {option.model}
                        </option>
                      {/each}
                    </optgroup>
                  {/each}
                </Select>
              </label>
              <label class="flex min-w-0 flex-1 flex-col gap-1">
                <span class="text-xs">Thinking Level</span>
                <Select
                  name="reasoning_effort"
                  size="sm"
                  class="w-full"
                  ariaLabel="Thinking Level"
                  bind:value={row.reasoning_effort}
                  onchange={() => (row.stale_reasoning_effort = false)}
                >
                  <option value="">{t("options.subagent.inherit_parent")}</option>
                  {#each row.reasoning_levels as level (level)}
                    <option value={level}>{level}</option>
                  {/each}
                </Select>
              </label>
            </div>
            {#if row.invalid_selection}
              <p class="text-xs text-warning">
                {t("options.subagent.stale_model_notice")}
              </p>
            {/if}
            {#if row.stale_reasoning_effort}
              <p class="text-xs text-warning">
                {t("options.subagent.stale_reasoning_notice")}
              </p>
            {/if}
            <label class="flex flex-col gap-1">
              <span class="text-xs">{t("options.subagent.description_label")}</span>
              <Input
                type="text"
                name="description"
                maxlength={200}
                placeholder={t("options.subagent.description_placeholder")}
                size="sm"
                class="w-full"
                bind:value={row.description}
              />
            </label>
            <div class="flex justify-end">
              <Button
                type="button"
                tone="ghost"
                size="xs"
                class="text-error"
                dataAttrs={{ "data-preset-remove": "" }}
                onclick={() => removeRow(row._id)}
              >
                <Icon name="trash" />{t("options.subagent.remove_row")}
              </Button>
            </div>
          </div>
        {/each}
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <Button
          type="button"
          tone="ghost"
          size="sm"
          dataAttrs={{ "data-preset-add": "" }}
          onclick={() => void addRow()}
        >
          <Icon name="plus" />{t("options.subagent.add_row")}
        </Button>
        <div class="flex flex-1 justify-end">
          <Button type="submit" tone="primary" size="sm" disabled={saving}>
            <Icon name="floppy-disk" />{saving ? t("common.saving") : t("options.subagent.save_presets")}
          </Button>
        </div>
      </div>
    </form>
  </Panel>

  <Panel id="subagent-max-duration" bodyClass="gap-4">
    <CardTitle class="text-base">{t("options.subagent.max_duration_title")}</CardTitle>
    <form data-duration-form="" class="flex flex-col gap-3" onsubmit={onSubmitDuration}>
      <Field
        label={t("options.agent.max_duration_label")}
        forId="subagent-max-duration-m"
        hint={t("options.subagent.max_duration_hint")}
      >
        <Input
          id="subagent-max-duration-m"
          name="max_duration_m"
          type="number"
          min={0}
          max={10080}
          step={1}
          size="sm"
          class="w-40"
          bind:value={maxDurationValue}
        />
      </Field>
      <div class="flex justify-end">
        <Button type="submit" tone="primary" size="sm" disabled={savingDuration}>
          <Icon name="floppy-disk" />{savingDuration ? t("common.saving") : t("options.agent.save")}
        </Button>
      </div>
    </form>
  </Panel>
  {/snippet}
</OptionsPage>
