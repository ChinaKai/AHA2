import {modelWireOptions, runtimeWireValue, type ModelWire} from "./backends.js";
import type {DetectedModel, Model} from "./types.js";
import type {ModelHealthView} from "./ui_helpers.js";

function protocolHealth(model: DetectedModel | undefined, wire: ModelWire): "ok" | "rate_limited" | undefined {
  const status = model?.capabilities?.[wire];
  if (status === "supported") return "ok";
  if (status === "rate_limited") return "rate_limited";
}

export function healthFromModelProbe(model: DetectedModel | undefined, wire: string): ModelHealthView | undefined {
  const status = protocolHealth(model, runtimeWireValue(wire));
  return status ? {status, source: "protocol_probe"} : undefined;
}

export function addedModelBackends(models: Model[], providerID: string): Map<string, Set<string>> {
  const added = new Map<string, Set<string>>();
  for (const model of models) {
    if (model.provider_id !== providerID || !model.wire_model) continue;
    if (!added.has(model.wire_model)) added.set(model.wire_model, new Set());
    added.get(model.wire_model)!.add(model.backend);
  }
  return added;
}

// Prefer the wire that can add the most remaining models. Break ties with
// successful probes, then the backend's normal protocol order.
export function preferredModelWire(backend: string, models: Array<DetectedModel | undefined>): ModelWire {
  const options = modelWireOptions(backend);
  let preferred = options[0].value;
  let bestScore = -1;
  for (const {value} of options) {
    let score = 0;
    for (const model of models) {
      const health = protocolHealth(model, value);
      if (health) score += models.length + 1 + Number(health === "ok");
    }
    if (score > bestScore) {
      preferred = value;
      bestScore = score;
    }
  }
  return preferred;
}

export function planModelAdd(
  ids: string[],
  targets: Array<{backend: string; wire: ModelWire}>,
  added: Map<string, Set<string>>,
  catalog: DetectedModel[],
  results: Map<string, DetectedModel>,
  allowUnverified: boolean,
) {
  const byID = new Map(catalog.map(model => [model.id, model]));
  const models: Array<{id: string; backend: string; wire_api: ModelWire; max_input_tokens: number; max_output_tokens: number}> = [];
  let duplicates = 0;
  let unverified = 0;
  for (const id of ids) {
    const probed = results.get(id);
    const model = probed ?? byID.get(id);
    for (const {backend, wire} of targets) {
      if (added.get(id)?.has(backend)) {
        duplicates++;
        continue;
      }
      if (!protocolHealth(probed, wire)) {
        unverified++;
        if (!allowUnverified) continue;
      }
      models.push({id, backend, wire_api: wire, max_input_tokens: model?.max_input_tokens || 0, max_output_tokens: model?.max_output_tokens || 0});
    }
  }
  return {models, duplicates, unverified};
}
