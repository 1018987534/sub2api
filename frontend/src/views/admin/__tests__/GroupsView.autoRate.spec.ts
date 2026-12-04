import { defineComponent, h } from "vue";
import { flushPromises, mount } from "@vue/test-utils";
import { createPinia } from "pinia";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type { AdminGroup } from "@/types";
import GroupsView from "@/views/admin/GroupsView.vue";

const {
  listGroups,
  getModelAllowlistCandidates,
  getUsageSummary,
  getCapacitySummary,
  getLiveCapability,
  createGroup,
  updateGroup,
} = vi.hoisted(() => ({
  listGroups: vi.fn(),
  getModelAllowlistCandidates: vi.fn(),
  getUsageSummary: vi.fn(),
  getCapacitySummary: vi.fn(),
  getLiveCapability: vi.fn(),
  createGroup: vi.fn(),
  updateGroup: vi.fn(),
}));

vi.mock("@/api/admin", () => ({
  adminAPI: {
    groups: {
      list: listGroups,
      getAll: vi.fn(),
      getModelAllowlistCandidates,
      getUsageSummary,
      getCapacitySummary,
      getLiveCapability,
      create: createGroup,
      update: updateGroup,
      delete: vi.fn(),
      duplicate: vi.fn(),
      updateSortOrder: vi.fn(),
    },
    accounts: {
      list: vi.fn(),
      getById: vi.fn(),
    },
  },
}));

vi.mock("@/stores/app", () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
  }),
}));

vi.mock("@/stores/onboarding", () => ({
  useOnboardingStore: () => ({
    isCurrentStep: vi.fn(() => false),
    nextStep: vi.fn(),
  }),
}));

vi.mock("vue-i18n", async () => {
  const actual = await vi.importActual<typeof import("vue-i18n")>("vue-i18n");
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  };
});

const sourceGroup = {
  id: 42,
  name: "OpenAI",
  description: null,
  platform: "openai",
  rate_multiplier: 1,
  rpm_limit: 0,
  is_exclusive: false,
  status: "active",
  subscription_type: "standard",
  daily_limit_usd: null,
  weekly_limit_usd: null,
  monthly_limit_usd: null,
  long_context_pricing_enabled: true,
  force_openai_fast: false,
  force_openai_ultrafast: false,
  free_openai_fast: false,
  model_pricing: [],
  profit_control_enabled: false,
  profit_min_margin: 0,
  profit_safety_buffer: 0,
  allow_image_generation: false,
  allow_batch_image_generation: false,
  image_rate_independent: false,
  image_rate_multiplier: 1,
  batch_image_discount_multiplier: 0.5,
  batch_image_hold_multiplier: 0.6,
  image_price_1k: null,
  image_price_2k: null,
  image_price_4k: null,
  video_rate_independent: false,
  video_rate_multiplier: 1,
  video_price_480p: null,
  video_price_720p: null,
  video_price_1080p: null,
  web_search_price_per_call: null,
  search_price_per_1k: null,
  audio_realtime_price_per_min: null,
  audio_tts_price_per_million_chars: null,
  audio_stt_price_per_hour: null,
  peak_rate_enabled: false,
  peak_start: "",
  peak_end: "",
  peak_rate_multiplier: 1,
  claude_code_only: false,
  fallback_group_id: null,
  fallback_group_id_on_invalid_request: null,
  allow_messages_dispatch: false,
  allow_live: false,
  require_oauth_only: false,
  require_privacy_set: false,
  created_at: "2026-09-05T00:00:00Z",
  updated_at: "2026-09-05T00:00:00Z",
  model_routing: null,
  model_routing_enabled: false,
  mcp_xml_inject: true,
  supported_model_scopes: [],
  account_count: 1,
  active_account_count: 1,
  rate_limited_account_count: 0,
  models_list_config: undefined,
  codex_models_manifest_config: {
    enabled: false,
    account_ids: [],
    fallback_to_scheduler: false,
  },
  sort_order: 10,
} satisfies AdminGroup;

const AppLayoutStub = defineComponent({
  template: "<main><slot /></main>",
});

const TablePageLayoutStub = defineComponent({
  template: '<section><slot name="filters" /><slot name="table" /><slot name="pagination" /></section>',
});

const DataTableStub = defineComponent({
  props: {
    data: { type: Array, default: () => [] },
  },
  template: '<div><div v-if="data.length"><slot name="cell-actions" :row="data[0]" /></div></div>',
});

const BaseDialogStub = defineComponent({
  props: {
    show: { type: Boolean, default: false },
  },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>',
});

// 表单提交前会调用这些子组件的 validate()，自动桩不提供该方法。
const ValidatingFieldStub = defineComponent({
  setup(_, { expose }) {
    expose({ validate: () => true, resetValidation: () => undefined });
    return () => h("div");
  },
});

const mountView = () =>
  mount(GroupsView, {
    global: {
      plugins: [createPinia()],
      stubs: {
        AppLayout: AppLayoutStub,
        TablePageLayout: TablePageLayoutStub,
        DataTable: DataTableStub,
        Pagination: true,
        BaseDialog: BaseDialogStub,
        ConfirmDialog: true,
        EmptyState: true,
        Select: true,
        PlatformIcon: true,
        Icon: true,
        GroupCapacityBadge: true,
        GroupRateMultipliersModal: true,
        GroupRPMOverridesModal: true,
        ReasoningEffortPolicyFields: ValidatingFieldStub,
        CodexManifestAccountsField: ValidatingFieldStub,
        PricingEntryCard: true,
        VueDraggable: true,
      },
    },
  });

const openEditDialog = async (group: AdminGroup) => {
  listGroups.mockResolvedValue({
    items: [group],
    total: 1,
    page: 1,
    page_size: 20,
    pages: 1,
  });
  const wrapper = mountView();
  await flushPromises();
  const editButton = wrapper
    .findAll("button")
    .find((button) => button.text().includes("common.edit"));
  expect(editButton).toBeTruthy();
  await editButton!.trigger("click");
  await flushPromises();
  return wrapper;
};


describe("GroupsView automatic multiplier", () => {
  beforeEach(() => {
    localStorage.clear();
    vi.clearAllMocks();
    listGroups.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 1 });
    getModelAllowlistCandidates.mockResolvedValue([]);
    getUsageSummary.mockResolvedValue([]);
    getCapacitySummary.mockResolvedValue([]);
    getLiveCapability.mockResolvedValue({ supported: false });
    createGroup.mockResolvedValue({});
    updateGroup.mockResolvedValue({});
  });

  it("defaults off for older groups and leaves manual price editable", async () => {
    const wrapper = await openEditDialog(sourceGroup);
    expect((wrapper.get('[data-testid="edit-auto-rate"]').element as HTMLInputElement).checked).toBe(false);
    expect(wrapper.get('[data-tour="group-form-multiplier"]').attributes('disabled')).toBeUndefined();
    await wrapper.get('#edit-group-form').trigger('submit');
    await flushPromises();
    expect(updateGroup.mock.calls[0][1].auto_rate_enabled).toBe(false);
    wrapper.unmount();
  });

  it("can enable automatic pricing independently of the scheduling gate", async () => {
    const wrapper = await openEditDialog({ ...sourceGroup, profit_min_margin: 0.3 });
    await wrapper.get('[data-testid="edit-auto-rate"]').setValue(true);
    expect(wrapper.text()).toContain('admin.groups.autoRate.formula');
    expect(wrapper.get('[data-tour="group-form-multiplier"]').attributes('disabled')).toBeDefined();
    expect(wrapper.findAll('input[type="number"]').some(input => (input.element as HTMLInputElement).value === '30')).toBe(true);
    await wrapper.get('#edit-group-form').trigger('submit');
    await flushPromises();
    expect(updateGroup.mock.calls[0][1]).toMatchObject({ auto_rate_enabled: true, profit_control_enabled: false, profit_min_margin: 0.3, profit_safety_buffer: 0 });
    wrapper.unmount();
  });

  it.each(['anthropic', 'deepseek'])("loads saved settings for %s without turning on the gate", async platform => {
    const wrapper = await openEditDialog({ ...sourceGroup, platform, auto_rate_enabled: true, profit_min_margin: 0.3, profit_safety_buffer: 0.05 });
    expect((wrapper.get('[data-testid="edit-auto-rate"]').element as HTMLInputElement).checked).toBe(true);
    await wrapper.get('#edit-group-form').trigger('submit');
    await flushPromises();
    expect(updateGroup.mock.calls[0][1]).toMatchObject({ auto_rate_enabled: true, profit_control_enabled: false, profit_min_margin: 0.3, profit_safety_buffer: 0.05 });
    wrapper.unmount();
  });

  it("can turn automatic pricing off and edit the manual price", async () => {
    const wrapper = await openEditDialog({ ...sourceGroup, auto_rate_enabled: true });
    await wrapper.get('[data-testid="edit-auto-rate"]').setValue(false);
    const rate = wrapper.get('[data-tour="group-form-multiplier"]');
    expect(rate.attributes('disabled')).toBeUndefined();
    await rate.setValue('0.77');
    await wrapper.get('#edit-group-form').trigger('submit');
    await flushPromises();
    expect(updateGroup.mock.calls[0][1]).toMatchObject({ auto_rate_enabled: false, rate_multiplier: 0.77 });
    wrapper.unmount();
  });

  it("rejects invalid margin even with the scheduling gate off", async () => {
    const wrapper = await openEditDialog({ ...sourceGroup, auto_rate_enabled: true, profit_min_margin: 0.9, profit_safety_buffer: 0.1 });
    await wrapper.get('#edit-group-form').trigger('submit');
    await flushPromises();
    expect(updateGroup).not.toHaveBeenCalled();
    wrapper.unmount();
  });

  it("new groups default off and can opt in with a margin", async () => {
    const wrapper = mountView();
    await flushPromises();
    const create = wrapper.findAll('button').find(button => button.text().includes('admin.groups.createGroup'));
    expect(create).toBeTruthy();
    await create!.trigger('click');
    await flushPromises();
    expect((wrapper.get('[data-testid="create-auto-rate"]').element as HTMLInputElement).checked).toBe(false);
    await wrapper.get('[data-testid="create-auto-rate"]').setValue(true);
    const name = wrapper.get('#create-group-form input[type="text"]');
    await name.setValue('KIRO test');
    await wrapper.get('#create-group-form').trigger('submit');
    await flushPromises();
    expect(createGroup).toHaveBeenCalledTimes(1);
    expect(createGroup.mock.calls[0][0]).toMatchObject({ auto_rate_enabled: true, profit_control_enabled: false });
    wrapper.unmount();
  });
});
