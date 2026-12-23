<script lang="ts" module>
  import { t } from "../../i18n";
  /** エージェント設定画面の初期データ（Go の optionsAgentDTO に対応）。 */
  export interface AgentOptionsInitialData {
    max_duration_m: number;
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
  import Input from "../../ui/Input.svelte";
  import OptionsPage from "../../ui/OptionsPage.svelte";
  import Panel from "../../ui/Panel.svelte";
  import ToastItem from "../../ui/ToastItem.svelte";

  interface AgentSaveResponse {
    max_duration_m: number;
    notice: string;
  }

  let { data }: { data: AgentOptionsInitialData } = $props();

  let value = $state(String(data.max_duration_m));
  let notice = $state(data.notice);
  let error = $state("");
  let saving = $state(false);

  async function onSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (saving) return;
    notice = "";
    error = "";

    const trimmed = String(value ?? "").trim();
    if (!/^\d+$/.test(trimmed)) {
      error = t("options.agent.error.invalid_integer");
      return;
    }
    const minutes = Number.parseInt(trimmed, 10);
    if (minutes > 10080) {
      error = t("options.agent.error.range");
      return;
    }

    saving = true;
    try {
      const res = await optionsPost<AgentSaveResponse>(
        `${data.base_path}/options/agent`,
        data.csrf_token,
        { max_duration_m: minutes },
      );
      value = String(res.max_duration_m);
      notice = res.notice;
    } catch (err) {
      error = errorMessage(err);
    } finally {
      saving = false;
    }
  }
</script>

<OptionsPage current="agent" title={t("options.agent.title")} basePath={data.base_path}>
  {#snippet description()}{t("options.agent.description")}{/snippet}
  {#snippet snippet()}
  <ToastItem message={error || notice} tone={error ? "error" : "success"} onclose={() => { error = ""; notice = ""; }} />

  <Panel id="agent-max-duration" bodyClass="gap-5">
    <form class="flex flex-col gap-3" onsubmit={onSubmit}>
      <Field
        label={t("options.agent.max_duration_label")}
        forId="agent-max-duration-m"
        hint={t("options.agent.max_duration_hint")}
      >
        <Input
          id="agent-max-duration-m"
          name="max_duration_m"
          type="number"
          min={0}
          max={10080}
          step={1}
          size="sm"
          class="w-40"
          bind:value
        />
      </Field>
      <div class="flex justify-end">
        <Button type="submit" tone="primary" size="sm" disabled={saving}>
          <Icon name="floppy-disk" />{saving ? t("common.saving") : t("options.agent.save")}
        </Button>
      </div>
    </form>
  </Panel>
  {/snippet}
</OptionsPage>
