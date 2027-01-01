// SPDX-License-Identifier: AGPL-3.0-or-later

import { requestJson, requestValidated } from './client';
import type { components } from './openapi.generated';
import {
  ApplyConfigDraftResponseSchema,
  BPRulePreviewResponseSchema,
  CollectorRunListSchema,
  ConfigDraftListSchema,
  ConfigDraftSchema,
  ConfigObjectSchemaResponseSchema,
  DefaultSavedViewResponseSchema,
  DiscoveryRuleListSchema,
  DiscoveryRunSchema,
  DraftValidationResponseSchema,
  EventConsoleResponseSchema,
  HostAnalysisResultSchema,
  ObjectProvenanceSchema,
  PerfdataBatchResponseSchema,
  RenderBlockResponseSchema,
  SLAComplianceResponseSchema,
  SLATrendResponseSchema,
  SavedViewListSchema,
  SavedViewSchema,
  SourceListSchema,
  SourceSyncOutcomeSchema,
  WeatherResponseSchema,
} from './schemas';
import type { DiscoveryRule, DiscoveryRun, ObjectType, ValidationIssue } from './types';

type Schemas = components['schemas'];
type MakeOptional<T, K extends keyof T> = Omit<T, K> & Partial<Pick<T, K>>;

export type { DiscoveryRule };

export type SLAComplianceStatus = Schemas['SLAComplianceItem']['status'];

export type SLAComplianceItem = Omit<Schemas['SLAComplianceItem'], 'object_type'> & {
  object_type: ObjectType;
};

export type SLADailyRollupPoint = Omit<Schemas['SLADailyRollup'], 'object_type'> & {
  object_type: ObjectType;
};

export type SLATrendResponse = Omit<Schemas['SLATrendResponse'], 'points'> & {
  points: SLADailyRollupPoint[];
};

export type SLAComplianceAlert = Omit<Schemas['SLAComplianceAlert'], 'object_type'> & {
  object_type: ObjectType;
};

export type SLAComplianceResponse = Omit<Schemas['ComplianceResult'], 'items' | 'alerts'> & {
  items: SLAComplianceItem[];
  alerts: SLAComplianceAlert[];
};

export type SavedViewKind = Schemas['SavedView']['kind'];
export type ShareScope = NonNullable<Schemas['SavedView']['share_scope']>;
export type ShareAccess = NonNullable<Schemas['SavedView']['share_access']>;

export type PortalWidgetType =
  | 'counters'
  | 'weather'
  | 'problems'
  | 'events'
  | 'multi_perfdata'
  | 'sla_summary'
  | 'markdown_note';

export interface PortalWidgetConfig {
  id: string;
  type: PortalWidgetType;
  title: string;
  span?: 1 | 2;
  config: Record<string, unknown>;
}

export type SavedView = Schemas['SavedView'];

export type DefaultSavedViewResponse = Schemas['DefaultSavedViewResponse'];

export type WeatherGroupBy = 'realm' | 'hostgroup' | 'servicegroup' | 'business_impact';

export type WeatherTile = Omit<
  MakeOptional<
    Schemas['WeatherTile'],
    | 'hosts_pending'
    | 'services_pending'
    | 'unhandled_critical'
    | 'unhandled_warning'
    | 'handled_problems'
  >,
  'group_by'
> & {
  group_by: WeatherGroupBy;
};

export type WeatherResponse = Omit<Schemas['WeatherResponse'], 'group_by' | 'tiles'> & {
  group_by: WeatherGroupBy;
  tiles: WeatherTile[];
};

export type ConsoleEvent = Omit<Schemas['ConsoleEvent'], 'object_type'> & {
  object_type: ObjectType;
};

export type EventConsoleResponse = Omit<
  MakeOptional<Schemas['EventConsoleResponse'], 'open_problems_count' | 'next_cursor'>,
  'events'
> & {
  has_more?: boolean;
  events: ConsoleEvent[];
};

export type PerfdataBatchTarget = Schemas['PerfdataBatchTarget'];

export type PerfdataBatchSeries = Schemas['PerfdataBatchSeries'];

export type PerfdataBatchResponse = Schemas['PerfdataBatchResponse'];

export type BPRulePreviewResponse = Schemas['BPRulePreview'];

export type InventoryAsset = Schemas['InventoryAsset'];

export type FormFieldSchema = Schemas['FormFieldSchema'];

export type ConfigObjectSchemaResponse = Schemas['ConfigObjectSchemaResponse'];

export type FieldProvenance = Schemas['FieldProvenance'];

export type ObjectProvenance = Schemas['ObjectProvenance'];

export type RenderBlockResponse = Schemas['RenderConfigBlockResponse'];

export type ConfigDraftChange = Schemas['ConfigDraftChange'];

export type ConfigDraft = Schemas['ConfigDraft'];

export type DraftValidationResponse = Omit<
  Schemas['ValidateConfigDraftResponse'],
  'errors' | 'warnings'
> & {
  errors: ValidationIssue[];
  warnings: ValidationIssue[];
};

export type ApplyConfigDraftResponse = Schemas['ApplyConfigDraftResponse'];

export type CollectorSource = Schemas['CollectorSource'];

export type CollectorRun = Schemas['CollectorRun'];

export type SourceListItem = Schemas['CollectorSourceView'];

export type SourceSyncOutcome = Schemas['SyncOutcome'];

export type HostAnalyzeRequest = Schemas['HostAnalyzeRequest'];

export type HostAnalysisResult = Schemas['HostAnalysisResult'];

// Compile-time OpenAPI <-> enterprise TypeScript compatibility checks (zero runtime cost).
type _AssertAssignable<From, To> = From extends To ? true : never;
type _EnterpriseOpenAPIChecks = [
  _AssertAssignable<SLAComplianceItem, Schemas['SLAComplianceItem']>,
  _AssertAssignable<SLAComplianceAlert, Schemas['SLAComplianceAlert']>,
  _AssertAssignable<SLAComplianceResponse, Schemas['ComplianceResult']>,
  _AssertAssignable<SLADailyRollupPoint, Schemas['SLADailyRollup']>,
  _AssertAssignable<SLATrendResponse, Schemas['SLATrendResponse']>,
  _AssertAssignable<SavedView, Schemas['SavedView']>,
  _AssertAssignable<DefaultSavedViewResponse, Schemas['DefaultSavedViewResponse']>,
  _AssertAssignable<PerfdataBatchTarget, Schemas['PerfdataBatchTarget']>,
  _AssertAssignable<PerfdataBatchSeries, Schemas['PerfdataBatchSeries']>,
  _AssertAssignable<PerfdataBatchResponse, Schemas['PerfdataBatchResponse']>,
  _AssertAssignable<WeatherResponse, Omit<Schemas['WeatherResponse'], 'tiles'> & { tiles: WeatherTile[] }>,
  _AssertAssignable<ConsoleEvent, Schemas['ConsoleEvent']>,
  _AssertAssignable<BPRulePreviewResponse, Schemas['BPRulePreview']>,
  _AssertAssignable<DiscoveryRule, Schemas['DiscoveryRule']>,
  _AssertAssignable<InventoryAsset, Schemas['InventoryAsset']>,
  _AssertAssignable<FormFieldSchema, Schemas['FormFieldSchema']>,
  _AssertAssignable<ConfigObjectSchemaResponse, Schemas['ConfigObjectSchemaResponse']>,
  _AssertAssignable<FieldProvenance, Schemas['FieldProvenance']>,
  _AssertAssignable<ObjectProvenance, Schemas['ObjectProvenance']>,
  _AssertAssignable<RenderBlockResponse, Schemas['RenderConfigBlockResponse']>,
  _AssertAssignable<ConfigDraftChange, Schemas['ConfigDraftChange']>,
  _AssertAssignable<ConfigDraft, Schemas['ConfigDraft']>,
  _AssertAssignable<Schemas['ValidateConfigDraftResponse'], DraftValidationResponse>,
  _AssertAssignable<ApplyConfigDraftResponse, Schemas['ApplyConfigDraftResponse']>,
  _AssertAssignable<CollectorSource, Schemas['CollectorSource']>,
  _AssertAssignable<CollectorRun, Schemas['CollectorRun']>,
  _AssertAssignable<SourceListItem, Schemas['CollectorSourceView']>,
  _AssertAssignable<SourceSyncOutcome, Schemas['SyncOutcome']>,
  _AssertAssignable<HostAnalyzeRequest, Schemas['HostAnalyzeRequest']>,
  _AssertAssignable<HostAnalysisResult, Schemas['HostAnalysisResult']>,
];
export type EnterpriseOpenAPITypeCompatibilityVerified = _EnterpriseOpenAPIChecks;

export const enterpriseApi = {
  slaCompliance: (params: {
    from?: string;
    window?: string;
    target_pct?: number;
    warning_margin_pct?: number;
    include_soft?: boolean;
  }): Promise<SLAComplianceResponse> => {
    const qs = new URLSearchParams();
    if (params.from) qs.set('from', params.from);
    if (params.window) qs.set('window', params.window);
    if (params.target_pct !== undefined) qs.set('target_pct', String(params.target_pct));
    if (params.warning_margin_pct !== undefined) {
      qs.set('warning_margin_pct', String(params.warning_margin_pct));
    }
    if (params.include_soft) qs.set('include_soft', 'true');
    const s = qs.toString();
    return requestValidated(
      `/api/v1/reports/sla-compliance${s ? `?${s}` : ''}`,
      SLAComplianceResponseSchema,
    );
  },
  slaTrend: (params: {
    window?: string;
    host?: string;
    service?: string;
  }): Promise<SLATrendResponse> => {
    const qs = new URLSearchParams();
    if (params.window) qs.set('window', params.window);
    if (params.host) qs.set('host', params.host);
    if (params.service) qs.set('service', params.service);
    const s = qs.toString();
    return requestValidated(
      `/api/v1/reports/sla-trend${s ? `?${s}` : ''}`,
      SLATrendResponseSchema,
    );
  },
  listViews: (params?: { kind?: SavedViewKind; team?: string }): Promise<SavedView[]> => {
    const qs = new URLSearchParams();
    if (params?.kind) qs.set('kind', params.kind);
    if (params?.team) qs.set('team', params.team);
    const s = qs.toString();
    return requestValidated(`/api/v1/views${s ? `?${s}` : ''}`, SavedViewListSchema);
  },
  defaultView: (): Promise<DefaultSavedViewResponse> =>
    requestValidated('/api/v1/views/default', DefaultSavedViewResponseSchema),
  createView: (payload: Schemas['CreateSavedViewRequest']): Promise<SavedView> =>
    requestValidated('/api/v1/views', SavedViewSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  updateView: (id: string, payload: Schemas['UpdateSavedViewRequest']): Promise<SavedView> =>
    requestValidated(`/api/v1/views/${encodeURIComponent(id)}`, SavedViewSchema, {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteView: (id: string): Promise<undefined> =>
    requestJson<undefined>(`/api/v1/views/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  perfdataBatch: (payload: Schemas['PerfdataBatchRequest']): Promise<PerfdataBatchResponse> =>
    requestValidated('/api/v1/perfdata/batch', PerfdataBatchResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  weather: (groupBy: WeatherGroupBy): Promise<WeatherResponse> =>
    requestValidated(`/api/v1/weather?group_by=${encodeURIComponent(groupBy)}`, WeatherResponseSchema),
  events: (params: {
    kind?: string;
    state?: string;
    q?: string;
    unhandled?: boolean;
    limit?: number;
    cursor?: string;
  }): Promise<EventConsoleResponse> => {
    const qs = new URLSearchParams();
    if (params.kind) qs.set('kind', params.kind);
    if (params.state) qs.set('state', params.state);
    if (params.q) qs.set('q', params.q);
    if (params.unhandled) qs.set('unhandled', 'true');
    if (params.limit) qs.set('limit', String(params.limit));
    if (params.cursor) qs.set('cursor', params.cursor);
    const s = qs.toString();
    return requestValidated(`/api/v1/events${s ? `?${s}` : ''}`, EventConsoleResponseSchema);
  },
  previewBPRule: (payload: Schemas['BPRulePreviewRequest']): Promise<BPRulePreviewResponse> =>
    requestValidated('/api/v1/bp-rules/preview', BPRulePreviewResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  listDiscoveryRules: (): Promise<DiscoveryRule[]> =>
    requestValidated('/api/v1/discovery/rules', DiscoveryRuleListSchema),
  analyzeInventory: (payload: Schemas['DiscoveryAnalyzeRequest']): Promise<DiscoveryRun> =>
    requestValidated('/api/v1/discovery/analyze', DiscoveryRunSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  configObjectSchema: (): Promise<ConfigObjectSchemaResponse> =>
    requestValidated('/api/v1/config/object-schema', ConfigObjectSchemaResponseSchema),
  configProvenance: (params: {
    type: string;
    name?: string;
    host?: string;
    service?: string;
  }): Promise<ObjectProvenance> => {
    const qs = new URLSearchParams({ type: params.type });
    if (params.name) qs.set('name', params.name);
    if (params.host) qs.set('host', params.host);
    if (params.service) qs.set('service', params.service);
    return requestValidated(`/api/v1/config/provenance?${qs.toString()}`, ObjectProvenanceSchema);
  },
  renderConfigBlock: (payload: Schemas['RenderConfigBlockRequest']): Promise<RenderBlockResponse> =>
    requestValidated('/api/v1/config/render-block', RenderBlockResponseSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  listConfigDrafts: (status?: string): Promise<ConfigDraft[]> =>
    requestValidated(
      `/api/v1/config/drafts${status ? `?status=${encodeURIComponent(status)}` : ''}`,
      ConfigDraftListSchema,
    ),
  createConfigDraft: (
    payload: Omit<Schemas['CreateConfigDraftRequest'], 'changes'> & {
      changes: ConfigDraftChange[];
    },
  ): Promise<ConfigDraft> =>
    requestValidated('/api/v1/config/drafts', ConfigDraftSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  createBulkConfigDraft: (
    payload: Omit<Schemas['BulkConfigDraftRequest'], 'targets'> & {
      targets: Array<Omit<Schemas['BlockKey'], 'type'> & { type?: string }>;
    },
  ): Promise<ConfigDraft> =>
    requestValidated('/api/v1/config/drafts/bulk', ConfigDraftSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  deleteConfigDraft: (id: string): Promise<undefined> =>
    requestJson<undefined>(`/api/v1/config/drafts/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  validateConfigDraft: (id: string): Promise<DraftValidationResponse> =>
    requestValidated(
      `/api/v1/config/drafts/${encodeURIComponent(id)}/validate`,
      DraftValidationResponseSchema,
      {
        method: 'POST',
      },
    ),
  submitConfigDraft: (id: string): Promise<ConfigDraft> =>
    requestValidated(`/api/v1/config/drafts/${encodeURIComponent(id)}/submit`, ConfigDraftSchema, {
      method: 'POST',
    }),
  applyConfigDraft: (id: string, reviewNote?: string): Promise<ApplyConfigDraftResponse> =>
    requestValidated(
      `/api/v1/config/drafts/${encodeURIComponent(id)}/apply`,
      ApplyConfigDraftResponseSchema,
      {
        method: 'POST',
        body: JSON.stringify(reviewNote ? { review_note: reviewNote } : {}),
      },
    ),
  listSources: (): Promise<SourceListItem[]> =>
    requestValidated('/api/v1/sources', SourceListSchema),
  listSourceRuns: (source?: string): Promise<CollectorRun[]> =>
    requestValidated(
      `/api/v1/sources/runs${source ? `?source=${encodeURIComponent(source)}` : ''}`,
      CollectorRunListSchema,
    ),
  runSource: (name: string): Promise<SourceSyncOutcome> =>
    requestValidated(`/api/v1/sources/${encodeURIComponent(name)}/run`, SourceSyncOutcomeSchema, {
      method: 'POST',
    }),
  analyzeSingleHost: (payload: HostAnalyzeRequest): Promise<HostAnalysisResult> =>
    requestValidated('/api/v1/discovery/host-analyze', HostAnalysisResultSchema, {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
};
