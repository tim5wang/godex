import { useEffect, useRef, useState } from "react";
import { Alert, Button, Collapse, Empty, Input, Segmented, Select, Space, Spin, Typography } from "antd";
import { useQuery } from "@tanstack/react-query";
import { useI18n } from "../../i18n";
import { workContextQueryKey } from "../../lib/apiWorkContext";
import { getWorkMemoryConcepts, getWorkMemoryNeighborhood, getWorkMemoryRepresentations, type ConceptWeight, type WorkMemoryEntity, type WorkMemoryRepresentation } from "../../lib/apiWorkMemoryCuration";
import { knowledgePageNavigation } from "./memoryNavigation";
import { useSettingsStore } from "../../store/settings";
import { useNodeContextStore } from "../../store/nodeContext";

export function DesktopMemoryGraph({ contextId, onFact }: { contextId: string; onFact: (id: string) => void }) {
  const { t } = useI18n();
  const tr = (key: string, vars?: Record<string, string | number>) => t(`workDesktop.${key}`, vars);
  const token = useSettingsStore((state) => state.token) || null;
  const nodeID = useNodeContextStore((state) => state.nodeID);
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [focusId, setFocusId] = useState("");
  const [weight, setWeight] = useState<ConceptWeight>("facts");
  const [representationKind, setRepresentationKind] = useState<"all" | WorkMemoryRepresentation["kind"]>("all");
  const concepts = useQuery({
    queryKey: workContextQueryKey(token, nodeID, "memory-concepts", contextId, query, weight),
    queryFn: () => getWorkMemoryConcepts(token, contextId, query, weight),
    enabled: open,
  });
  const neighborhood = useQuery({
    queryKey: workContextQueryKey(token, nodeID, "memory-neighborhood", contextId, focusId),
    queryFn: () => getWorkMemoryNeighborhood(token, contextId, focusId),
    enabled: open && !!focusId,
  });
  const representations = useQuery({
    queryKey: workContextQueryKey(token, nodeID, "memory-representations", contextId, query),
    queryFn: () => getWorkMemoryRepresentations(token, contextId, query),
    enabled: open,
  });
  const selected = concepts.data?.items.find((concept) => concept.variants.some((variant) => variant.id === focusId));
  const focus = neighborhood.data?.focus;
  const neighbors = neighborhood.data?.neighbors ?? [];
  const labels = new Map([...(focus ? [focus] : []), ...neighbors].map((entity) => [entity.id, entity.name]));
  const edges = neighborhood.data?.relations ?? [];
  const evidence = selected?.evidence ?? focus?.evidence.filter((proof) => proof.current) ?? [];
  // Navigation is resolved against the whole loaded page set, not the filtered
  // view: hiding a page by kind must not silently break the link to it.
  const navigation = knowledgePageNavigation(representations.data ?? []);
  return <Collapse size="small" onChange={(keys) => setOpen(keys.length > 0)} items={[{
    key: "concepts", label: tr("conceptGraph"), children: <Space orientation="vertical" style={{ width: "100%" }}>
      <Input.Search allowClear placeholder={tr("conceptSearch")} onSearch={(value) => { setFocusId(""); setQuery(value); }} />
      <Segmented<ConceptWeight> size="small" value={weight} onChange={setWeight} options={[
        { value: "facts", label: tr("conceptWeightFacts") },
        { value: "recent", label: tr("conceptWeightRecent") },
      ]} />
      {concepts.isError || neighborhood.isError ? <Alert type="warning" title={tr("conceptUnavailable")} /> : null}
      {concepts.isLoading ? <Spin /> : !concepts.data?.items.length ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} /> : <Space wrap>
        {concepts.data.items.map((concept) => {
          const count = weight === "recent" ? concept.recent_fact_count ?? 0 : concept.evidence.length;
          return <Button
            key={concept.name} size="small" type={concept === selected ? "primary" : "text"}
            onClick={() => setFocusId((concept.variants.find((variant) => variant.active) ?? concept.variants[0]!).id)}
            title={tr(weight === "recent" ? "conceptRecentFactCount" : "conceptFactCount", { count })}
            style={{ fontSize: Math.min(24, 12 + 2 * Math.log2(1 + count)), height: "auto", minHeight: 24 }}
          >{concept.name}</Button>;
        })}
      </Space>}
      {selected && selected.variants.length > 1 && <Space wrap>
        <Typography.Text type="secondary">{tr("conceptGraphScope")}</Typography.Text>
        <Select size="small" virtual={false} aria-label={tr("conceptGraphScope")} value={focusId} onChange={setFocusId} options={selected.variants.map((variant) => ({
          value: variant.id, label: [variant.kind, variant.applicability].filter(Boolean).join(" · "),
        }))} />
      </Space>}
      {neighborhood.isLoading && <Spin />}
      {focus && <>
        <Typography.Text strong>{focus.name}</Typography.Text>
        {edges.length ? <NeighborhoodDiagram focus={focus} neighbors={neighbors} onFocus={setFocusId} /> : <Typography.Text type="secondary">{tr("conceptNoRelations")}</Typography.Text>}
        {edges.map((edge) => <Space key={edge.id} wrap>
          <Typography.Text>{labels.get(edge.from_id) ?? edge.from_id} → {labels.get(edge.to_id) ?? edge.to_id}</Typography.Text>
          <Button size="small" onClick={() => onFact(edge.fact_id)}>{tr("conceptEvidence")}</Button>
        </Space>)}
      </>}
      {evidence.map((proof) => <Button key={proof.fact_id} type="link" size="small" onClick={() => onFact(proof.fact_id)}>
        {proof.source || proof.fact_id} · v{proof.fact_version}
      </Button>)}
      {representations.data?.length ? <>
        <Typography.Text strong>{tr("memoryRepresentations")}</Typography.Text>
        <Segmented<string> size="small" value={representationKind} onChange={(value) => setRepresentationKind(value as typeof representationKind)} options={[
          { value: "all", label: tr("memoryRepresentationAll") },
          { value: "topic", label: tr("memoryRepresentationTopic") },
          { value: "index", label: tr("memoryRepresentationIndex") },
          { value: "learning", label: tr("memoryRepresentationLearning") },
        ]} />
        <Space orientation="vertical" style={{ width: "100%" }}>
          {representations.data.filter((item) => representationKind === "all" || item.kind === representationKind).map((item) => <div key={item.id}>
            <Typography.Text strong>{item.title}</Typography.Text>
            <Typography.Paragraph type="secondary" style={{ whiteSpace: "pre-wrap", marginBottom: 4 }}>{item.content}</Typography.Paragraph>
            {item.trigger ? <Typography.Paragraph type="secondary" style={{ marginBottom: 4 }}><Typography.Text strong>{tr("memoryRepresentationTrigger")}</Typography.Text> {item.trigger}</Typography.Paragraph> : null}
            {item.failure_mode ? <Typography.Paragraph type="secondary" style={{ marginBottom: 4 }}><Typography.Text strong>{tr("memoryRepresentationFailure")}</Typography.Text> {item.failure_mode}</Typography.Paragraph> : null}
            {item.validated_method ? <Typography.Paragraph type="secondary" style={{ marginBottom: 4 }}><Typography.Text strong>{tr("memoryRepresentationMethod")}</Typography.Text> {item.validated_method}</Typography.Paragraph> : null}
            {item.counterexample ? <Typography.Paragraph type="secondary" style={{ marginBottom: 4 }}><Typography.Text strong>{tr("memoryRepresentationCounterexample")}</Typography.Text> {item.counterexample}</Typography.Paragraph> : null}
            <NavigationLines navigation={navigation.get(item.id)} outgoingLabel={tr("memoryRepresentationLinks")} incomingLabel={tr("memoryRepresentationBacklinks")} />
            {item.last_referenced_at ? <Typography.Text type="secondary">{tr("memoryRepresentationUsed", { time: new Date(item.last_referenced_at).toLocaleString() })}</Typography.Text> : null}
            <Space wrap>{item.source_fact_ids.map((id) => <Button key={id} size="small" type="link" onClick={() => onFact(id)}>{tr("conceptEvidence")}</Button>)}</Space>
          </div>)}
        </Space>
      </> : null}
    </Space>,
  }]} />;
}


// NavigationLines renders the one-hop relations of a knowledge page.
//
// The links column was already stored but never displayed, so a page that pointed
// at four siblings looked isolated in the UI. Both directions are shown because
// they answer different questions: outgoing is "what does this page lead to",
// incoming is "which pages cite it". Nothing is rendered when neither direction
// resolves, so an unlinked page does not get an empty labelled row.
function NavigationLines({ navigation, outgoingLabel, incomingLabel }: {
  navigation?: { outgoing: string[]; incoming: string[] };
  outgoingLabel: string;
  incomingLabel: string;
}) {
  if (!navigation || (!navigation.outgoing.length && !navigation.incoming.length)) return null;
  return <>
    {navigation.outgoing.length ? <Typography.Paragraph type="secondary" style={{ marginBottom: 4 }}>
      <Typography.Text strong>{outgoingLabel}</Typography.Text> {navigation.outgoing.join(", ")}
    </Typography.Paragraph> : null}
    {navigation.incoming.length ? <Typography.Paragraph type="secondary" style={{ marginBottom: 4 }}>
      <Typography.Text strong>{incomingLabel}</Typography.Text> {navigation.incoming.join(", ")}
    </Typography.Paragraph> : null}
  </>;
}

const graphWidth = 560;
const graphHeight = 320;
function neighborPosition(index: number, count: number) {
  const angle = index * (2 * Math.PI / count) - Math.PI / 2;
  return { x: graphWidth / 2 + 190 * Math.cos(angle), y: graphHeight / 2 + 120 * Math.sin(angle) };
}

function NeighborhoodDiagram({ focus, neighbors, onFocus }: { focus: WorkMemoryEntity; neighbors: WorkMemoryEntity[]; onFocus: (id: string) => void }) {
  const drawing = useRef<HTMLCanvasElement>(null);
  useEffect(() => {
    const context = drawing.current?.getContext("2d");
    if (!context) return;
    context.clearRect(0, 0, graphWidth, graphHeight);
    context.strokeStyle = "#7d92ac";
    for (let index = 0; index < neighbors.length; index++) {
      const { x, y } = neighborPosition(index, neighbors.length);
      context.beginPath();
      context.moveTo(graphWidth / 2, graphHeight / 2);
      context.lineTo(x, y);
      context.stroke();
    }
  }, [neighbors]);
  return <div style={{ maxWidth: "100%", overflowX: "auto" }}>
    <div style={{ position: "relative", width: graphWidth, height: graphHeight }}>
      <canvas ref={drawing} width={graphWidth} height={graphHeight} aria-hidden="true" style={{ position: "absolute" }} />
      <Button size="small" type="primary" title={focus.name} style={{ position: "absolute", left: "50%", top: "50%", transform: "translate(-50%, -50%)", maxWidth: 152, overflow: "hidden", textOverflow: "ellipsis" }}>{focus.name}</Button>
      {neighbors.map((neighbor, index) => {
        const { x, y } = neighborPosition(index, neighbors.length);
        return <Button key={neighbor.id} size="small" title={neighbor.name} onClick={() => onFocus(neighbor.id)} style={{
          position: "absolute", left: x, top: y, transform: "translate(-50%, -50%)", maxWidth: 140, overflow: "hidden", textOverflow: "ellipsis",
        }}>{neighbor.name}</Button>;
      })}
    </div>
  </div>;
}
