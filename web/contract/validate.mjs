// Proposed contract conformance adapter, not an authorization or filesystem implementation.
import { decodeResponse } from "./decode.mjs";


function isRecord(value         )                      {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}
export function record(value         )             {
  return isRecord(value) ? value : {};
}
function noNull(value         )       {
  if (value === null) throw new Error("null");
  if (Array.isArray(value)) value.forEach(noNull);
  else if (isRecord(value)) Object.values(value).forEach(noNull);
}
export function decodeObservation(
  raw                     ,
  kind                        ,
)          {
  const length =
    typeof raw === "string" ? new TextEncoder().encode(raw).length : raw.length;
  if (length > (kind === "request" ? 65536 : 1048576))
    throw new Error("observation_size");
  const result = decodeResponse(raw);
  noNull(result);
  return result;
}
function canonicalPath(value         , empty         )          {
  if (
    typeof value !== "string" ||
    new TextEncoder().encode(value).length > 1024
  )
    return false;
  if (!value) return empty;
  return (
    !value.includes("\\") &&
    !Array.from(value).some(
      (character) =>
        character.charCodeAt(0) < 32 || character.charCodeAt(0) === 127,
    ) &&
    !value.startsWith("/") &&
    !/^[A-Za-z]:/u.test(value) &&
    value
      .split("/")
      .every(
        (part) =>
          part !== "" &&
          part !== "." &&
          part !== ".." &&
          part.toLowerCase() !== ".git",
      )
  );
}
function time(value         )         {
  if (
    typeof value !== "string" ||
    !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,3})?Z$/u.test(value)
  )
    return NaN;
  const result = Date.parse(value);
  return Number.isFinite(result) &&
    new Date(result).toISOString().slice(0, 19) === value.slice(0, 19)
    ? result
    : NaN;
}
function ordered(items         , property        )          {
  return (
    Array.isArray(items) &&
    items.every((item, index) => {
      const value = record(item)[property];
      return (
        typeof value === "string" &&
        (index === 0 || String(record(items[index - 1])[property]) < value)
      );
    })
  );
}
function checkpointErrors(value         )           {
  const cp = record(value);
  if (cp.kind !== "workspace") return [];
  const members = Array.isArray(cp.members) ? cp.members : [];
  const errors           = [];
  if (
    !members.length ||
    !ordered(members, "name") ||
    !members.some((m) => record(m).name === cp.checkpoint_repository)
  )
    errors.push("checkpoint_vector");
  for (const member of members) {
    const m = record(member);
    if (
      typeof m.commit !== "string" ||
      m.commit.length !== (m.object_format === "sha256" ? 64 : 40)
    )
      errors.push("object_format");
  }
  const coordinator = record(
    members.find((m) => record(m).name === cp.checkpoint_repository),
  );
  if (
    typeof cp.seal !== "string" ||
    cp.seal.length !== (coordinator.object_format === "sha256" ? 64 : 40)
  )
    errors.push("seal_format");
  return errors;
}
// A time observation is either unknown or a valid recorded time; never invented.
function knownTime(value         )          {
  if (value === undefined) return true;
  const t = record(value);
  return t.status !== "known" || Number.isFinite(time(t.at));
}
// held_since describes the current lease only; needs_person times are real times.
function heldErrors(b            )           {
  const errors           = [];
  if (
    b.held_since !== undefined &&
    b.availability !== "held" &&
    record(b.held_since).status === "known"
  )
    errors.push("held_since");
  if (!knownTime(b.held_since)) errors.push("time");
  for (const need of Array.isArray(b.needs_person) ? b.needs_person : []) {
    const since = record(need).since;
    if (since !== undefined && !Number.isFinite(time(since)))
      errors.push("time");
  }
  return errors;
}
// The detail fields each history kind may carry.
const timelineDetail                           = {
  archive_refused: ["reason"],
  phase_changed: ["from", "to"],
  recovered: ["commit"],
  checkpoint_recorded: ["members"],
  checkpoint_confirmed: ["members", "commit"],
};
// The detail fields a history kind must carry.
const timelineDetailRequired                           = {
  archive_refused: ["reason"],
  phase_changed: ["from", "to"],
};
function timelineErrors(r            )           {
  const errors           = [];
  const items = Array.isArray(r.items) ? r.items.map(record) : [];
  if (r.coverage === "unavailable" && items.length !== 0)
    errors.push("history_coverage");
  let previous = Infinity,
    previousId = Infinity;
  const ids = new Set         ();
  for (const item of items) {
    const at = time(item.at);
    if (!Number.isFinite(at)) errors.push("time");
    // Newest first; history ids descend among history items.
    if (at > previous) errors.push("timeline_order");
    previous = at;
    if (item.source === "history") {
      if (Number(item.id) >= previousId || ids.has(item.id))
        errors.push("timeline_order");
      previousId = Number(item.id);
      ids.add(item.id);
      // Identical refusals fold into one row with a count and a last-seen time.
      const folded = item.count !== undefined || item.last_at !== undefined;
      if (
        folded &&
        (item.kind !== "archive_refused" ||
          item.count === undefined ||
          item.last_at === undefined ||
          !(time(item.last_at) >= at))
      )
        errors.push("timeline_fold");
      const allowed = timelineDetail[String(item.kind)] ?? [];
      if (Object.keys(record(item.detail)).some((k) => !allowed.includes(k)))
        errors.push("timeline_detail");
      const detail = record(item.detail);
      if (
        (timelineDetailRequired[String(item.kind)] ?? []).some(
          (k) => detail[k] === undefined,
        )
      )
        errors.push("timeline_detail");
    } else {
      if ((item.outcome === "known") !== (item.exit_code !== undefined))
        errors.push("timeline_outcome");
      if (item.finished_at !== undefined && !(time(item.finished_at) >= at))
        errors.push("time");
    }
  }
  return errors;
}
// Bytes come only for one path; without a path the result is a paged file list.
function diffErrors(r            , request             )           {
  const errors           = [];
  const list = r.files !== undefined;
  if (list !== (request?.path === undefined)) errors.push("diff_list");
  // A cut list says so on its first page, a cut file on its last.
  if (r.truncated === true) {
    if (list ? request?.cursor !== undefined : r.complete !== true)
      errors.push("diff_truncated");
  }
  for (const file of Array.isArray(r.files) ? r.files : []) {
    const f = record(file);
    if (!canonicalPath(f.path, false)) errors.push("path");
    if (
      f.hidden === true &&
      (f.additions !== undefined || f.deletions !== undefined)
    )
      errors.push("hidden");
  }
  return errors;
}
export async function observationErrors(
  kind                        ,
  value         ,
  request             ,
  status = 200,
)                    {
  const body = record(value),
    errors           = [];
  if (kind === "request") {
    if (
      body.path !== undefined &&
      !canonicalPath(body.path, body.operation === "tree")
    )
      errors.push("path");
    if (
      body.operation === "inventory" &&
      (body.cursor !== undefined) !== (body.snapshot !== undefined)
    )
      errors.push("inventory_cursor");
    // A first timeline page is fresh; a continuation names its snapshot and cursor.
    if (
      body.operation === "timeline" &&
      (body.cursor !== undefined) !== (body.snapshot !== undefined)
    )
      errors.push("timeline_cursor");
    return errors;
  }
  if (body.ok === false) {
    const codes                         = {
      invalid_request: 400,
      forbidden: 403,
      not_found: 404,
      unavailable: 503,
      stale_snapshot: 409,
      snapshot_expired: 410,
      content_unavailable: 409,
    };
    if (codes[String(record(body.error).code)] !== status)
      errors.push("http_status");
    if (body.operation !== undefined && body.operation !== request?.operation)
      errors.push("operation");
    return errors;
  }
  if (status !== 200) errors.push("http_status");
  if (body.operation !== request?.operation) errors.push("operation");
  if (request?.snapshot !== undefined && body.snapshot !== request.snapshot)
    errors.push("snapshot");
  const at = time(body.observed_at),
    until = time(body.expires_at);
  if (
    !Number.isFinite(at) ||
    !Number.isFinite(until) ||
    until < at ||
    until - at > 300000
  )
    errors.push("snapshot_time");
  const r = record(body.result);
  for (const field of [
    "key",
    "bench_id",
    "member",
    "path",
    "run_id",
    "base_checkpoint",
    "offset",
    "compare",
  ])
    if (request?.[field] !== undefined && r[field] !== request[field])
      errors.push("identity");
  if (
    ["inventory", "checkpoints", "tree", "diff", "timeline"].includes(
      String(body.operation),
    ) &&
    r.complete !== (r.next_cursor === undefined)
  )
    errors.push("page_complete");
  if (body.operation === "inventory") {
    const items = Array.isArray(r.items) ? r.items : [];
    if (!ordered(items, "key")) errors.push("inventory_order");
    for (const item of items) {
      const b = record(item),
        names = Array.isArray(b.member_names) ? b.member_names : [];
      if (
        new Set(names).size !== names.length ||
        names.some(
          (name, index) =>
            index > 0 && String(names[index - 1]) >= String(name),
        )
      )
        errors.push("member_names");
      if (b.kind === "scalar" ? names.length !== 0 : names.length === 0)
        errors.push("member_names");
      if (
        (b.transfer_state !== undefined ||
          [
            "materializing",
            "initializing",
            "prepared",
            "archived",
            "reaping",
            "reaped",
            "reclaiming",
            "reclaimed",
          ].includes(String(b.phase))) &&
        b.availability === "unleased"
      )
        errors.push("availability");
      // A reclaiming or reclaimed bench is released: it is never held either.
      if (
        ["reclaiming", "reclaimed"].includes(String(b.phase)) &&
        b.availability === "held"
      )
        errors.push("availability");
      if (b.pending_checkpoint === true && b.availability === "unleased")
        errors.push("availability");
      if (
        (b.availability === "held" && b.holder === undefined) ||
        (b.availability === "unleased" && b.holder !== undefined)
      )
        errors.push("holder_state");
      const holder = record(b.holder);
      if (
        (holder.source === "run" && typeof holder.run !== "string") ||
        (holder.source === "agent" && typeof holder.agent !== "string")
      )
        errors.push("holder_identity");
      errors.push(...heldErrors(b));
      if (b.checkpoint !== undefined) {
        const cp = record(b.checkpoint);
        if (cp.kind !== b.kind) errors.push("checkpoint_kind");
        errors.push(...checkpointErrors(cp));
        if (
          b.kind === "workspace" &&
          JSON.stringify(
            (Array.isArray(cp.members) ? cp.members : []).map(
              (m) => record(m).name,
            ),
          ) !== JSON.stringify(names)
        )
          errors.push("member_names");
      }
    }
  }
  if (body.operation === "checkpoints") {
    const items = Array.isArray(r.items) ? r.items : [];
    if (
      (r.coverage === "latest_only" &&
        (items.length > 1 || r.complete !== true)) ||
      (r.coverage === "unavailable" && items.length !== 0)
    )
      errors.push("history_coverage");
    const ids = items.map((item) => record(record(item).checkpoint).id);
    if (new Set(ids).size !== ids.length) errors.push("history_duplicate");
    for (const item of items) {
      const entry = record(item);
      if (
        (entry.time_source === "recorded") !==
          (entry.confirmed_at !== undefined) ||
        (entry.confirmed_at !== undefined &&
          !Number.isFinite(time(entry.confirmed_at)))
      )
        errors.push("history_time");
      errors.push(...checkpointErrors(entry.checkpoint));
    }
  }
  if (
    ["tree", "file", "diff"].includes(String(body.operation)) &&
    r.member !== request?.member
  )
    errors.push("identity");
  if (body.operation === "tree")
    for (const item of Array.isArray(r.entries) ? r.entries : []) {
      const e = record(item);
      if (!canonicalPath(e.name, false) || String(e.name).includes("/"))
        errors.push("path");
      if (e.kind === "symlink" && e.readable !== false) errors.push("symlink");
      // A hidden name is listed with no bytes, no size and never as readable.
      if (e.hidden === true && (e.size !== undefined || e.readable !== false))
        errors.push("hidden");
      // An ignored directory is one entry, never walked or sized.
      if (
        e.ignored === true &&
        (e.kind !== "directory" || e.size !== undefined)
      )
        errors.push("ignored");
    }
  if (body.operation === "diff") errors.push(...diffErrors(r, request));
  if (body.operation === "now") {
    errors.push(...heldErrors(r));
    if (
      (r.availability === "held" && r.holder === undefined) ||
      (r.availability !== "held" && r.holder !== undefined)
    )
      errors.push("holder_state");
    for (const field of ["last_write", "checkpoint_confirmed_at"])
      if (!knownTime(r[field])) errors.push("time");
    if (
      record(r.checkpoint_confirmed_at).status === "known" &&
      r.checkpoint === undefined
    )
      errors.push("checkpoint_time");
    if (r.checkpoint !== undefined)
      errors.push(...checkpointErrors(r.checkpoint));
  }
  if (body.operation === "host") {
    if (Number(r.benches_held) > Number(r.benches)) errors.push("host_counts");
  }
  if (body.operation === "timeline") errors.push(...timelineErrors(r));
  if (r.data_base64 !== undefined) {
    const raw = typeof r.data_base64 === "string" ? r.data_base64 : "";
    const bytes = decodeBase64(raw);
    if (
      encodeBase64(bytes) !== raw ||
      bytes.length > 65536 ||
      bytes.length > Number(request?.length ?? 65536)
    )
      errors.push("content_size");
    if (await digest(bytes) !== r.content_sha256)
      errors.push("content_digest");
    if (body.operation === "file" || body.operation === "log") {
      const total = Number(
        body.operation === "file" ? r.total_bytes : r.observed_bytes,
      );
      const end = Number(r.offset) + bytes.length;
      if (!Number.isSafeInteger(end) || end > total)
        errors.push("content_range");
      if (r.complete !== (end === total)) errors.push("content_complete");
    }
  }
  if (body.operation === "log") {
    if (r.capture !== "sealed" && r.capture_complete !== false)
      errors.push("log_completeness");
    if (
      ["absent", "collected"].includes(String(r.capture)) &&
      (r.data_base64 !== undefined || r.content_sha256 !== undefined)
    )
      errors.push("log_unavailable");
    if (
      ["sealed", "interrupted", "unsealed"].includes(String(r.capture)) &&
      (r.data_base64 === undefined || r.content_sha256 === undefined)
    )
      errors.push("log_unavailable");
    if ((r.data_base64 !== undefined) !== (r.content_sha256 !== undefined))
      errors.push("content_digest");
    if (
      ["interrupted", "unsealed", "absent"].includes(String(r.capture)) &&
      r.outcome !== "unknown"
    )
      errors.push("log_outcome");
  }
  return errors;
}

function decodeBase64(value        )             {try {return Uint8Array.from(atob(value), c=>c.charCodeAt(0));}catch {return new Uint8Array();}}
function encodeBase64(value            )         {return btoa(String.fromCharCode(...value));}
async function digest(value            )                  {return Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256",value)),b=>b.toString(16).padStart(2,"0")).join("");}
