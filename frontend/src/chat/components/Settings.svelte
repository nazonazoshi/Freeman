<script lang="ts">
  import { t } from "../../i18n";
  import type { SessionSettingsDTO } from "../types";

  let {
    settings,
    disabled,
    onSave,
    onFooter,
  }: {
    settings: SessionSettingsDTO;
    disabled: boolean;
    onSave: (modelIndex: string, effort: string) => Promise<boolean>;
    onFooter: (model: string, provider: string) => void;
  } = $props();

  let modelIndex = $state(settings.current_model_index);
  let effort = $state(settings.reasoning_effort);
  let saving = $state(false);
  // 保存に成功した値だけを「旧値」として保持する（失敗時の巻き戻し先）。
  let savedModel = settings.current_model_index;
  let savedEffort = settings.reasoning_effort;

  // 選択中モデルの使用可能な Thinking Level 一覧。
  const levels = $derived.by(() => {
    const opt = settings.model_options.find((o) => String(o.index) === String(modelIndex));
    return opt?.reasoning_levels?.length ? opt.reasoning_levels : settings.reasoning_levels;
  });

  // モデルを変えたら使えない Thinking Level は auto へ寄せる（chat.js と同仕様）。
  $effect(() => {
    if (levels.length && !levels.includes(effort)) effort = "auto";
  });

  // ビジョン非対応モデルの印（不明のモデルは付けない）。
  function visionLabel(opt: { vision_supported?: boolean }): string {
    if (opt?.vision_supported === false) return t("chat.settings.vision_unsupported");
    return "";
  }

  // bind:value は onchange より先に更新されるため、変更前の値は引数で渡す旧値を正とする。
  async function apply(prevModel: number, prevEffort: string) {
    if (saving || disabled) return;
    saving = true;
    const ok = await onSave(String(modelIndex), effort);
    saving = false;
    if (ok) {
      savedModel = modelIndex;
      savedEffort = effort;
      const opt = settings.model_options.find((o) => String(o.index) === String(modelIndex));
      if (opt) onFooter(opt.model_id, opt.provider);
      if (settings.current_model_index !== modelIndex) {
        // 保存でサーバー側の解決が変わった場合は再描画に任せる。
      }
    } else {
      modelIndex = prevModel;
      effort = prevEffort;
    }
  }

  function onModelChange() { void apply(savedModel, savedEffort); }
  function onEffortChange() { void apply(savedModel, savedEffort); }
</script>

<div class="fieldset">
  <label for="session-setting-model" class="fieldset-legend text-xs">{t("chat.settings.model")}</label>
  <select id="session-setting-model" name="model_index" data-session-setting class="select select-sm w-full text-xs" bind:value={modelIndex} disabled={disabled || saving} onchange={onModelChange}>
    <button><selectedcontent></selectedcontent></button>
    {#each settings.model_options as opt (opt.index)}
      <option value={opt.index} title="{opt.model_id} / {opt.provider}">{opt.model_id} / {opt.provider}{visionLabel(opt)}</option>
    {/each}
  </select>
</div>
<div class="fieldset">
  <label for="session-setting-effort" class="fieldset-legend text-xs">Thinking Level</label>
  <select id="session-setting-effort" name="reasoning_effort" data-session-setting class="select select-sm w-full" bind:value={effort} disabled={disabled || saving} onchange={onEffortChange}>
    <button><selectedcontent></selectedcontent></button>
    {#each levels as lvl (lvl)}
      <option value={lvl}>{lvl}</option>
    {/each}
  </select>
</div>
