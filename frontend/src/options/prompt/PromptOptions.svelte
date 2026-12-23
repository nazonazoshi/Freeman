<script lang="ts" module>
  import { t } from "../../i18n";
  /** プロンプト設定画面の初期データ（Go の optionsPromptDTO に対応）。 */
  export interface PromptOptionsInitialData {
    system_prompt_append: string;
    notice: string;
    base_path: string;
    csrf_token: string;
  }
</script>

<script lang="ts">
  import { errorMessage, optionsPost } from "../api";
  import Button from "../../ui/Button.svelte";
  import Field from "../../ui/Field.svelte";
  import Icon from "../../ui/Icon.svelte";
  import OptionsPage from "../../ui/OptionsPage.svelte";
  import Panel from "../../ui/Panel.svelte";
  import Textarea from "../../ui/Textarea.svelte";
  import ToastItem from "../../ui/ToastItem.svelte";

  interface PromptSaveResponse {
    system_prompt_append: string;
    notice: string;
  }

  let { data }: { data: PromptOptionsInitialData } = $props();

  let value = $state(data.system_prompt_append);
  let notice = $state(data.notice);
  let error = $state("");
  let saving = $state(false);

  async function onSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (saving) return;
    saving = true;
    notice = "";
    error = "";
    try {
      const res = await optionsPost<PromptSaveResponse>(
        `${data.base_path}/options/prompt`,
        data.csrf_token,
        { system_prompt_append: value },
      );
      value = res.system_prompt_append;
      notice = res.notice;
    } catch (err) {
      error = errorMessage(err);
    } finally {
      saving = false;
    }
  }
</script>

<OptionsPage current="prompt" title={t("options.page.prompt")} basePath={data.base_path}>
  {#snippet description()}{t("options.prompt.description")}{/snippet}
  {#snippet snippet()}
  <ToastItem message={error || notice} tone={error ? "error" : "success"} onclose={() => { error = ""; notice = ""; }} />

  <Panel id="system-prompt" bodyClass="gap-5">
    <form class="flex flex-col gap-3" onsubmit={onSubmit}>
      <Field
        label={t("options.prompt.label")}
        forId="system-prompt-append"
        hint={t("options.prompt.hint")}
      >
        <Textarea
          id="system-prompt-append"
          name="system_prompt_append"
          rows={10}
          class="w-full font-mono text-sm"
          placeholder={t("options.prompt.placeholder")}
          bind:value
        />
      </Field>
      <div class="flex justify-end">
        <Button type="submit" tone="primary" size="sm" disabled={saving}>
          <Icon name="floppy-disk" />{saving ? t("common.saving") : t("options.prompt.save")}
        </Button>
      </div>
    </form>
  </Panel>
  {/snippet}
</OptionsPage>
