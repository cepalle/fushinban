// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  ConfigDraftChange,
  ObjectProvenance,
  RenderBlockResponse,
} from '../../api/enterprise';
import { assertNever } from '../../utils/assertNever';
import { type DisplayText, type Message, msg, phrase } from '../../i18n/i18n';

export type ObjectFormKind = 'host' | 'service' | 'template' | 'hostgroup' | 'contact';

export interface ObjectTypeOption {
  readonly id: ObjectFormKind;
  readonly label: Message;
  readonly defaultPath: string;
}

export const OBJECT_TYPES: readonly ObjectTypeOption[] = [
  { id: 'host', label: msg('Host'), defaultPath: 'hosts.cfg' },
  { id: 'service', label: msg('Service'), defaultPath: 'services.cfg' },
  { id: 'template', label: msg('Template (register 0)'), defaultPath: 'templates.cfg' },
  { id: 'hostgroup', label: msg('Host Group'), defaultPath: 'hostgroups.cfg' },
  { id: 'contact', label: msg('Contact'), defaultPath: 'contacts.cfg' },
];

export interface ObjectFormNotice {
  readonly kind: 'success' | 'error';
  readonly message: DisplayText;
}

export interface RenderBlockRequestPayload {
  readonly path: string;
  readonly action: 'upsert';
  readonly object_type: string;
  readonly name: string;
  readonly host_name: string;
  readonly service_description: string;
  readonly directives: Readonly<Record<string, string>>;
}

export interface CreateDraftRequestPayload {
  readonly title: string;
  readonly changes: readonly ConfigDraftChange[];
}

export type ObjectPreviewState =
  | { readonly tag: 'stale' }
  | {
      readonly tag: 'rendering';
      readonly version: number;
      readonly request: RenderBlockRequestPayload;
    }
  | { readonly tag: 'fresh'; readonly version: number; readonly data: RenderBlockResponse };

export type ObjectStagingState =
  | { readonly tag: 'idle' }
  | {
      readonly tag: 'creating_draft';
      readonly version: number;
      readonly payload: CreateDraftRequestPayload;
    };

export interface ObjectFormModel {
  readonly objectType: ObjectFormKind;
  readonly targetPath: string;
  readonly fields: Readonly<Record<string, string>>;
  readonly draftTitle: string;
  readonly version: number;
  readonly preview: ObjectPreviewState;
  readonly stageWhenReady: boolean;
  readonly staging: ObjectStagingState;
  readonly provName: string;
  readonly provHost: string;
  readonly provenance: ObjectProvenance | null;
  readonly bulkTargets: string;
  readonly bulkKey: string;
  readonly bulkVal: string;
  readonly notice: ObjectFormNotice | null;
}

export type ObjectFormMsg =
  | { readonly type: 'select_object_type'; readonly objectType: ObjectFormKind }
  | { readonly type: 'set_target_path'; readonly path: string }
  | { readonly type: 'set_draft_title'; readonly title: string }
  | { readonly type: 'set_field'; readonly key: string; readonly value: string }
  | { readonly type: 'append_template'; readonly template: string }
  | { readonly type: 'request_preview' }
  | { readonly type: 'render_succeeded'; readonly version: number; readonly data: RenderBlockResponse }
  | { readonly type: 'render_failed'; readonly version: number; readonly message: DisplayText }
  | { readonly type: 'request_stage_draft' }
  | {
      readonly type: 'stage_draft_succeeded';
      readonly version: number;
      readonly draftId: string;
      readonly title: string;
    }
  | { readonly type: 'stage_draft_failed'; readonly version: number; readonly message: DisplayText }
  | { readonly type: 'set_prov_name'; readonly value: string }
  | { readonly type: 'set_prov_host'; readonly value: string }
  | { readonly type: 'provenance_loaded'; readonly provenance: ObjectProvenance }
  | { readonly type: 'provenance_failed'; readonly message: DisplayText }
  | { readonly type: 'set_bulk_targets'; readonly value: string }
  | { readonly type: 'set_bulk_key'; readonly value: string }
  | { readonly type: 'set_bulk_val'; readonly value: string }
  | { readonly type: 'bulk_draft_succeeded'; readonly title: string }
  | { readonly type: 'bulk_draft_failed'; readonly message: DisplayText }
  | { readonly type: 'dismiss_notice' };

export function defaultPathForObjectType(kind: ObjectFormKind): string {
  switch (kind) {
    case 'host':
      return 'hosts.cfg';
    case 'service':
      return 'services.cfg';
    case 'template':
      return 'templates.cfg';
    case 'hostgroup':
      return 'hostgroups.cfg';
    case 'contact':
      return 'contacts.cfg';
    default:
      return assertNever(kind, 'ObjectFormKind defaultPath');
  }
}

export function configObjectTypeFor(kind: ObjectFormKind): string {
  switch (kind) {
    case 'template':
      return 'host';
    case 'host':
    case 'service':
    case 'hostgroup':
    case 'contact':
      return kind;
    default:
      return assertNever(kind, 'ObjectFormKind configObjectType');
  }
}

export function createInitialObjectFormModel(): ObjectFormModel {
  return {
    objectType: 'host',
    targetPath: 'hosts.cfg',
    fields: {},
    draftTitle: '',
    version: 0,
    preview: { tag: 'stale' },
    stageWhenReady: false,
    staging: { tag: 'idle' },
    provName: '',
    provHost: '',
    provenance: null,
    bulkTargets: '',
    bulkKey: 'fushinban_sla_target',
    bulkVal: '99.9',
    notice: null,
  };
}

export function buildRenderBlockPayload(model: ObjectFormModel): RenderBlockRequestPayload {
  const cfgType = configObjectTypeFor(model.objectType);
  const directives: Record<string, string> = {};
  for (const [k, v] of Object.entries(model.fields)) {
    const trimmed = v.trim();
    if (trimmed) directives[k] = trimmed;
  }
  if (model.objectType === 'template' && !directives.register) {
    directives.register = '0';
  }
  return {
    path: model.targetPath.trim() || 'hosts.cfg',
    action: 'upsert',
    object_type: cfgType,
    name:
      directives.host_name ||
      directives.name ||
      directives.hostgroup_name ||
      directives.contact_name ||
      '',
    host_name: directives.host_name || '',
    service_description: directives.service_description || '',
    directives,
  };
}

export function buildStageDraftPayload(
  model: ObjectFormModel,
  preview: RenderBlockResponse,
): CreateDraftRequestPayload {
  const objLabel =
    model.fields.host_name ||
    model.fields.service_description ||
    model.fields.name ||
    model.fields.hostgroup_name ||
    model.fields.contact_name ||
    model.objectType;
  return {
    title:
      model.draftTitle.trim() ||
      `${preview.matched ? 'Update' : 'Add'} ${model.objectType} ${objLabel}`,
    changes: [
      {
        path: preview.path,
        action: 'upsert',
        content: preview.content,
        previous_content: preview.previous_content,
        expected_sha256: preview.expected_sha256,
        summary: `Form edit ${model.objectType} ${objLabel}`,
      },
    ],
  };
}

export function parseBulkTargetNames(raw: string): string[] {
  return raw
    .split(/\r?\n|,/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export function getFreshPreview(model: ObjectFormModel): RenderBlockResponse | null {
  return model.preview.tag === 'fresh' && model.preview.version === model.version
    ? model.preview.data
    : null;
}

export function isRenderingPreview(model: ObjectFormModel): boolean {
  return model.preview.tag === 'rendering';
}

export function isStagingDraft(model: ObjectFormModel): boolean {
  return (
    model.staging.tag === 'creating_draft' ||
    (model.stageWhenReady && model.preview.tag === 'rendering')
  );
}

function invalidatePreview(model: ObjectFormModel): ObjectFormModel {
  return {
    ...model,
    version: model.version + 1,
    preview: { tag: 'stale' },
    stageWhenReady: false,
  };
}

export function updateObjectForm(model: ObjectFormModel, msg: ObjectFormMsg): ObjectFormModel {
  switch (msg.type) {
    case 'select_object_type': {
      const base = invalidatePreview(model);
      return {
        ...base,
        objectType: msg.objectType,
        targetPath: defaultPathForObjectType(msg.objectType),
        fields: msg.objectType === 'template' ? { register: '0' } : {},
      };
    }

    case 'set_target_path':
      return {
        ...invalidatePreview(model),
        targetPath: msg.path,
      };

    case 'set_draft_title':
      return { ...model, draftTitle: msg.title };

    case 'set_field':
      return {
        ...invalidatePreview(model),
        fields: { ...model.fields, [msg.key]: msg.value },
      };

    case 'append_template': {
      const current = (model.fields.use ?? '')
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean);
      if (current.includes(msg.template)) {
        return model;
      }
      return {
        ...invalidatePreview(model),
        fields: { ...model.fields, use: [...current, msg.template].join(',') },
      };
    }

    case 'request_preview': {
      if (model.preview.tag === 'rendering' && model.preview.version === model.version) {
        return model.stageWhenReady ? { ...model, stageWhenReady: false } : model;
      }
      return {
        ...model,
        preview: {
          tag: 'rendering',
          version: model.version,
          request: buildRenderBlockPayload(model),
        },
        stageWhenReady: false,
      };
    }

    case 'render_succeeded': {
      if (msg.version !== model.version || model.preview.tag !== 'rendering') {
        return model;
      }
      const freshPreview: ObjectPreviewState = {
        tag: 'fresh',
        version: msg.version,
        data: msg.data,
      };
      if (model.stageWhenReady) {
        return {
          ...model,
          preview: freshPreview,
          stageWhenReady: false,
          staging: {
            tag: 'creating_draft',
            version: msg.version,
            payload: buildStageDraftPayload(model, msg.data),
          },
          notice: null,
        };
      }
      return {
        ...model,
        preview: freshPreview,
        notice: null,
      };
    }

    case 'render_failed': {
      if (msg.version !== model.version || model.preview.tag !== 'rendering') {
        return model;
      }
      return {
        ...model,
        preview: { tag: 'stale' },
        stageWhenReady: false,
        notice: { kind: 'error', message: msg.message },
      };
    }

    case 'request_stage_draft': {
      if (model.staging.tag === 'creating_draft') {
        return model;
      }
      switch (model.preview.tag) {
        case 'fresh': {
          if (model.preview.version === model.version) {
            return {
              ...model,
              stageWhenReady: false,
              staging: {
                tag: 'creating_draft',
                version: model.version,
                payload: buildStageDraftPayload(model, model.preview.data),
              },
            };
          }
          return {
            ...model,
            preview: {
              tag: 'rendering',
              version: model.version,
              request: buildRenderBlockPayload(model),
            },
            stageWhenReady: true,
          };
        }
        case 'rendering': {
          if (model.preview.version === model.version) {
            return { ...model, stageWhenReady: true };
          }
          return {
            ...model,
            preview: {
              tag: 'rendering',
              version: model.version,
              request: buildRenderBlockPayload(model),
            },
            stageWhenReady: true,
          };
        }
        case 'stale':
          return {
            ...model,
            preview: {
              tag: 'rendering',
              version: model.version,
              request: buildRenderBlockPayload(model),
            },
            stageWhenReady: true,
          };
        default:
          return assertNever(model.preview, 'ObjectPreviewState');
      }
    }

    case 'stage_draft_succeeded': {
      if (model.staging.tag !== 'creating_draft' || model.staging.version !== msg.version) {
        return model;
      }
      return {
        ...model,
        staging: { tag: 'idle' },
        notice: {
          kind: 'success',
          message: phrase('Staged draft "{title}" ({id}).', { title: msg.title, id: msg.draftId }),
        },
      };
    }

    case 'stage_draft_failed': {
      if (model.staging.tag !== 'creating_draft' || model.staging.version !== msg.version) {
        return model;
      }
      return {
        ...model,
        staging: { tag: 'idle' },
        notice: { kind: 'error', message: msg.message },
      };
    }

    case 'set_prov_name':
      return { ...model, provName: msg.value };

    case 'set_prov_host':
      return { ...model, provHost: msg.value };

    case 'provenance_loaded': {
      const localFields: Record<string, string> = {};
      for (const f of msg.provenance.fields) {
        if (f.source_type === 'local') {
          localFields[f.key] = f.value;
        }
      }
      return {
        ...invalidatePreview(model),
        provenance: msg.provenance,
        targetPath: msg.provenance.file,
        fields: localFields,
        notice: null,
      };
    }

    case 'provenance_failed':
      return {
        ...model,
        provenance: null,
        notice: { kind: 'error', message: msg.message },
      };

    case 'set_bulk_targets':
      return { ...model, bulkTargets: msg.value };

    case 'set_bulk_key':
      return { ...model, bulkKey: msg.value };

    case 'set_bulk_val':
      return { ...model, bulkVal: msg.value };

    case 'bulk_draft_succeeded':
      return {
        ...model,
        bulkTargets: '',
        notice: { kind: 'success', message: phrase('Bulk draft "{title}" created.', { title: msg.title }) },
      };

    case 'bulk_draft_failed':
      return {
        ...model,
        notice: { kind: 'error', message: msg.message },
      };

    case 'dismiss_notice':
      return { ...model, notice: null };

    default:
      return assertNever(msg, 'ObjectFormMsg');
  }
}
