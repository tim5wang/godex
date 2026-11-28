import { request } from "./apiClient";
import type { WorkFact } from "./apiWorkContext";

export interface WorkFactEdit {
  if_version: number;
  reason: string;
  title?: string;
  content?: string;
  frozen?: boolean;
  use?: boolean;
  undo?: boolean;
  confirm?: boolean;
}

export function editWorkFact(token: string | null, fact: WorkFact, input: WorkFactEdit) {
  return request<WorkFact>(
    `/v1/work-contexts/${encodeURIComponent(fact.context_id)}/facts/${encodeURIComponent(fact.id)}/curation`,
    { method: "PATCH", body: JSON.stringify(input) }, token,
  );
}

export interface WorkMemoryVerification {
  id: string;
  actor_id?: string;
  created_at: string;
  entries: Array<{ action: string; reason: string; changes: Array<{ before?: WorkFact; after: WorkFact }> }>;
}

export function getWorkMemoryVerifications(token: string | null, contextId: string) {
  return request<WorkMemoryVerification[]>(
    `/v1/work-contexts/${encodeURIComponent(contextId)}/memory/verifications`, { method: "GET" }, token,
  );
}

export interface WorkMemoryEntity {
  id: string;
  kind: string;
  name: string;
  active: boolean;
  evidence: Array<{ fact_id: string; fact_version: number; source: string; current: boolean }>;
}

export interface WorkMemoryRelation {
  id: string;
  from_id: string;
  to_id: string;
  kind: string;
  fact_id: string;
  active: boolean;
}

export interface WorkMemoryConcept {
  name: string;
  variants: Array<{ id: string; kind: string; applicability: string; active: boolean }>;
  evidence: WorkMemoryEntity["evidence"];
  recent_fact_count?: number;
}

export interface WorkMemoryRepresentation {
  id: string;
  kind: "topic" | "index" | "learning";
  title: string;
  content: string;
  trigger?: string;
  failure_mode?: string;
  validated_method?: string;
  counterexample?: string;
  source_fact_ids: string[];
  links?: string[];
  status: string;
  version: number;
  created_at: string;
  updated_at: string;
  last_referenced_at?: string;
}

export function getWorkMemoryRepresentations(token: string | null, contextId: string, query = "") {
  const params = new URLSearchParams({ q: query });
  return request<WorkMemoryRepresentation[]>(
    `/v1/work-contexts/${encodeURIComponent(contextId)}/memory/representations?${params}`, { method: "GET" }, token,
  );
}

export type ConceptWeight = "facts" | "recent";

export function getWorkMemoryConcepts(token: string | null, contextId: string, query: string, weight: ConceptWeight) {
  const params = new URLSearchParams({ limit: "60", q: query, weight });
  return request<{ items: WorkMemoryConcept[]; total: number }>(
    `/v1/work-contexts/${encodeURIComponent(contextId)}/memory/concepts?${params}`, { method: "GET" }, token,
  );
}

export function getWorkMemoryNeighborhood(token: string | null, contextId: string, entityId: string) {
  return request<{ focus: WorkMemoryEntity; neighbors: WorkMemoryEntity[]; relations: WorkMemoryRelation[] }>(
    `/v1/work-contexts/${encodeURIComponent(contextId)}/memory/entities/${encodeURIComponent(entityId)}/neighbors`, { method: "GET" }, token,
  );
}

export interface WorkMemoryExtraction {
  id: string;
  completed_at?: string;
  result?: { verification?: Array<{ fact_id: string; source_id: string; status: "applied" | "shadow" | "existing" | "held" }> };
}

export function getWorkMemoryExtractions(token: string | null, contextId: string) {
  return request<WorkMemoryExtraction[]>(
    `/v1/work-contexts/${encodeURIComponent(contextId)}/memory/extractions`, { method: "GET" }, token,
  );
}
