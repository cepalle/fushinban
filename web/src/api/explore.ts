// SPDX-License-Identifier: AGPL-3.0-or-later

import type { z } from 'zod';
import { selectionParams, type Selection } from '../explore/selection';
import { buildQuery, requestValidated } from './client';
import {
  DiagnosisSchema,
  PaginatedProblemsResponseSchema,
  ProblemCommandResponseSchema,
  ExploreResponseSchema,
  ProblemGroupsResponseSchema,
  type DiagnosisEventSchema,
  type DiagnosisFindingSchema,
  type DiagnosisMeasureSchema,
  type ExploreAddressSchema,
  type ExploreLevelSchema,
  type ExploreNodeSchema,
  type ExploreObjectSchema,
  type ProblemGroupBySchema,
  type ProblemGroupSchema,
} from './schemas';
import type { PaginatedResponse, ProblemSummary } from './types';

export type ExploreLevel = z.infer<typeof ExploreLevelSchema>;
export type ExploreNode = z.infer<typeof ExploreNodeSchema>;
export type ExploreObject = z.infer<typeof ExploreObjectSchema>;
export type ExploreAddress = z.infer<typeof ExploreAddressSchema>;
export type ExploreResponse = z.infer<typeof ExploreResponseSchema>;
export type ProblemGroupBy = z.infer<typeof ProblemGroupBySchema>;
export type ProblemGroup = z.infer<typeof ProblemGroupSchema>;
export type ProblemGroupsResponse = z.infer<typeof ProblemGroupsResponseSchema>;
export type Diagnosis = z.infer<typeof DiagnosisSchema>;
export type DiagnosisFinding = z.infer<typeof DiagnosisFindingSchema>;
export type DiagnosisMeasure = z.infer<typeof DiagnosisMeasureSchema>;
export type DiagnosisEvent = z.infer<typeof DiagnosisEventSchema>;

export type ProblemCommandResponse = z.infer<typeof ProblemCommandResponseSchema>;

export type ExploreShow = 'all' | 'problems' | 'unhandled';
export type ExploreSort = 'severity' | 'problems' | 'size' | 'name';

export interface ExploreParams {
  readonly groupBy: ExploreLevel;
  readonly selection?: Selection;
  readonly show?: ExploreShow;
  readonly state?: string;
  readonly q?: string;
  readonly sort?: ExploreSort;
  readonly summaryOnly?: boolean;
  readonly limit?: number;
  readonly offset?: number;
}

export interface ProblemSearch {
  readonly selection?: Selection;
  readonly symptom?: string;
  readonly state?: string;
  readonly unhandled?: boolean;
  readonly handled?: boolean;
  readonly q?: string;
  readonly limit?: number;
}

/** One command about every problem a search finds, however many they are. */
export type ProblemCommand =
  | {
      readonly action: 'acknowledge';
      readonly comment: string;
      readonly sticky: boolean;
      readonly persistent: boolean;
      readonly notify: boolean;
      readonly include_acknowledged: boolean;
    }
  | {
      readonly action: 'downtime';
      readonly comment: string;
      readonly start_time: string;
      readonly end_time: string;
    }
  | {
      readonly action: 'force_check';
    };

function problemQuery({ selection, symptom, state, unhandled, handled, q, limit }: ProblemSearch) {
  return {
    ...selectionParams(selection ?? {}),
    symptom: symptom || undefined,
    state: state || undefined,
    unhandled: unhandled || undefined,
    handled: handled || undefined,
    q: q || undefined,
    limit,
  };
}

export const exploreApi = {
  explore: (params: ExploreParams): Promise<ExploreResponse> => {
    const qs = buildQuery({
      group_by: params.groupBy,
      ...selectionParams(params.selection ?? {}),
      show: params.show === 'all' ? undefined : params.show,
      state: params.state || undefined,
      q: params.q || undefined,
      sort: params.sort === 'severity' ? undefined : params.sort,
      summary_only: params.summaryOnly ? 'true' : undefined,
      limit: params.limit,
      offset: params.offset || undefined,
    });
    return requestValidated(`/api/v1/explore?${qs}`, ExploreResponseSchema);
  },
  problemGroups: (
    params: ProblemSearch & { readonly groupBy: ProblemGroupBy; readonly offset?: number },
  ): Promise<ProblemGroupsResponse> => {
    const qs = buildQuery({
      group_by: params.groupBy,
      ...problemQuery(params),
      offset: params.offset || undefined,
    });
    return requestValidated(`/api/v1/problems/groups?${qs}`, ProblemGroupsResponseSchema);
  },
  problems: (
    params: ProblemSearch & { readonly cursor?: string },
  ): Promise<PaginatedResponse<ProblemSummary>> => {
    const qs = buildQuery({ ...problemQuery(params), cursor: params.cursor || undefined, envelope: 'true' });
    return requestValidated(`/api/v1/problems?${qs}`, PaginatedProblemsResponseSchema);
  },
  command: (search: ProblemSearch, command: ProblemCommand): Promise<ProblemCommandResponse> =>
    requestValidated('/api/v1/commands/problems', ProblemCommandResponseSchema, {
      method: 'POST',
      body: JSON.stringify({ ...problemQuery({ ...search, limit: undefined }), ...command }),
    }),
  diagnosis: (host: string, service?: string): Promise<Diagnosis> =>
    requestValidated(
      `/api/v1/diagnosis?${buildQuery({ host, service: service || undefined })}`,
      DiagnosisSchema,
    ),
};
