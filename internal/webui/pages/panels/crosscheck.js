import {
  crossCheckCSVLink,
  crossChecks,
  createCrossCheck,
  getCrossCheck,
  request,
  showList,
  verifyCrossCheck,
} from "../data/api.js";
import {bindDefinition, button, byID, element, options, useButton} from "../data/elements.js";
import {at, faultLabel, statusText} from "../data/reading.js";

const sideName = {a: "记录员甲档 A", b: "记录员乙档 B"};

function chip(status) {
  return element("span", statusText[status] ?? status, "status " + status);
}

function roster(title, hops, kind) {
  const box = element("details", null, "cross-roster-wrap");
  box.append(element("summary", title + "（" + hops.length + "）"));
  if (!hops.length) {
    box.append(element("p", kind === "pending" ? "此刻没有已接听未译出的交接。" : "此刻没有已译出到达的交接。", "muted"));
    return box;
  }
  const list = element("ul", null, "cross-roster");
  for (const hop of hops) {
    const line = element("li");
    const head = element("strong", hop.id + " · " + hop.from + " → " + hop.to);
    line.append(head);
    if (kind === "arrived") {
      const parent = hop.parent_id
        ? " · 上游 " + hop.parent_id + (hop.parent_arrived ? "（已到）" : "（当时未到）")
        : " · 直听原讲";
      line.append(element("p", "接听于段内 +" + hop.heard_elapsed_ms + " ms · 译出于段内 +" +
        hop.voiced_elapsed_ms + " ms" + parent));
    } else {
      line.append(element("p", "已接听于段内 +" + hop.heard_elapsed_ms + " ms · 记录中的译出在段内 +" +
        hop.voiced_elapsed_ms + " ms（晚于核对时刻，不计入到达）", "muted"));
    }
    list.append(line);
  }
  box.append(list);
  return box;
}

function renderSide(side) {
  const card = element("article", null, "result cross-side");
  const heading = element("div", null, "result-heading");
  heading.append(element("h3", sideName[side.label] + " · " + side.ref.show_id + " / 段号 " + side.origin.id));
  card.append(heading);
  const timing = element("dl");
  bindDefinition(timing, [
    ["原讲", side.origin.language + " · " + side.origin.speaker],
    ["该段开讲时点", at(side.timing.segment_start_ms) + "（本档时钟）"],
    ["同一经过时间", at(side.timing.elapsed_ms) + " 从开讲起"],
    ["本档核对截止", at(side.timing.cutoff_ms) + "（开讲 + 经过）"],
    ["档案指纹", side.snapshot_sha256.slice(0, 16) + "…"],
  ]);
  card.append(timing);

  const demands = element("div", null, "cross-demands");
  for (const result of side.report.results) {
    const row = element("div", null, "cross-demand");
    const head = element("div", null, "result-heading");
    head.append(element("strong", result.demand.target + " 语需求 · " + result.demand.id), chip(result.status));
    row.append(head);
    if (result.selected_id) {
      row.append(element("p", "获选交接 " + result.selected_id + " · 从开讲至译出 " + at(result.elapsed_ms) +
        " · 时限 " + at(result.demand.budget_ms)));
    } else if (result.status === "missing") {
      row.append(element("p", "核对时刻前没有该目标语的译出，按现存中继如实记录。", "muted"));
    }
    for (const candidate of result.candidates) {
      if (candidate.fault) {
        row.append(element("p", "未计入的候选 " + candidate.id + "：" + faultLabel(candidate.fault) +
          (candidate.fault.related_id ? "（关联 " + candidate.fault.related_id + "）" : ""), "fault"));
      }
    }
    demands.append(row);
  }
  card.append(demands);
  card.append(roster("当时确实已到的交接", side.arrived_handoffs, "arrived"));
  card.append(roster("现存中继：已接听未译出", side.pending_handoffs, "pending"));
  return card;
}

function cellFor(results) {
  const td = element("td");
  if (!results.length) {
    td.append(element("span", "该档所选段没有此目标语需求", "muted"));
    return td;
  }
  for (const result of results) {
    const block = element("div", "cross-cell");
    block.append(chip(result.status));
    if (result.selected_id) {
      block.append(element("p", result.selected_id + " · 段内 " + at(result.elapsed_ms)));
    } else {
      block.append(element("p", result.demand.id + " · " + result.candidates.length + " 个候选", "muted"));
    }
    td.append(block);
  }
  return td;
}

export function renderMaterial(material) {
  const host = byID("cross-result");
  host.replaceChildren();

  const banner = element("div", null, "cross-banner");
  banner.append(element("p", "对照口径：共同经过时间 " + material.request.elapsed_ms +
    " ms（从各自所选段开讲算起）；甲档截止 " + material.a.timing.cutoff_ms +
    " ms，乙档截止 " + material.b.timing.cutoff_ms + " ms，均为各档自己的场内时钟。"));
  const links = element("div", "exports");
  const csv = element("a", "下载本材料 CSV（两方时点可复算）");
  csv.href = crossCheckCSVLink(material.id);
  csv.download = "";
  const verify = button("按现存档案复算", async () => {
    try {
      const answer = await verifyCrossCheck(material.id);
      verify.textContent = answer.ok ? "复算一致 ✓" : "发现漂移";
      verify.className = answer.ok ? "soft" : "fault";
      byID("cross-status").textContent = answer.ok
        ? "已按两方档案的实际时点分别复算，结果与冻结材料一致。"
        : "复算漂移：" + (answer.drift || []).join("；");
    } catch (error) {
      verify.textContent = "复算失败";
      verify.className = "fault";
      byID("cross-status").textContent = error.message;
    }
  });
  verify.className = "soft";
  links.append(csv, verify);
  banner.append(links);
  host.append(banner);

  const table = element("table", null, "comparison cross-table");
  const head = element("thead");
  const headRow = element("tr");
  headRow.append(
    element("th", "目标语"),
    element("th", sideName.a + "（截止 " + material.a.timing.cutoff_ms + " ms）"),
    element("th", sideName.b + "（截止 " + material.b.timing.cutoff_ms + " ms）"),
  );
  head.append(headRow);
  const body = element("tbody");
  for (const row of material.rows) {
    const tr = element("tr");
    const key = element("th", row.Target);
    key.scope = "row";
    tr.append(key, cellFor(row.a), cellFor(row.b));
    body.append(tr);
  }
  table.append(head, body);
  host.append(table);
  host.append(
    element("div", null, "cross-sides"),
    renderSide(material.a),
    renderSide(material.b),
  );
  return material;
}

async function fillSegments(key) {
  const showID = byID("cross-show-" + key).value;
  const select = byID("cross-seg-" + key);
  if (!showID) {
    options(select, [], "");
    return;
  }
  const show = await request("/shows/" + encodeURIComponent(showID));
  const rows = show.segments.map(segment => [
    segment.id,
    segment.id + " · " + segment.language + " · 开讲 " + at(segment.at_ms),
  ]);
  const wanted = select.value;
  options(select, rows, rows.some(([value]) => value === wanted) ? wanted : (rows[0]?.[0] ?? ""));
}

async function fillShows(prefer) {
  const ids = await showList();
  for (const key of ["a", "b"]) {
    const select = byID("cross-show-" + key);
    const wanted = prefer?.[key] ?? select.value;
    const active = ids.includes(wanted) ? wanted : (key === "a" ? ids[0] : ids[1] ?? ids[0] ?? "");
    options(select, ids.map(id => [id, id]), active);
    await fillSegments(key);
  }
  return ids;
}

function renderList(items) {
  const host = byID("cross-list");
  if (!items.length) {
    host.replaceChildren(element("p", "还没有冻结的双档对照材料。", "muted"));
    return;
  }
  host.replaceChildren(...items.map(item => {
    const card = element("article", null, "journal-entry cross-entry");
    const header = element("div", null, "journal-header");
    header.append(element("strong", item.title || "未命名对照"));
    header.append(element("span", item.id + " · " + item.created_at));
    card.append(header);
    card.append(element("p", "经过时间 " + item.elapsed_ms + " ms · 甲 " + item.a.show_id + "/" +
      item.a.segment_id + " · 乙 " + item.b.show_id + "/" + item.b.segment_id +
      " · 目标语 " + (item.targets || []).join("、")));
    const toolbar = element("div", "pair");
    const read = button("回读材料", () => openMaterial(item.id));
    const csv = element("a", "CSV");
    csv.href = crossCheckCSVLink(item.id);
    csv.download = "";
    const verify = button("复算", () => verifyEntry(item.id, verifyLabel));
    const verifyLabel = element("span", null, "muted");
    toolbar.append(read, csv, verify, verifyLabel);
    card.append(toolbar);
    return card;
  }));
}

async function verifyEntry(id, label) {
  try {
    const answer = await verifyCrossCheck(id);
    label.textContent = answer.ok ? "可从两方时点分别复算，结果一致" : "漂移：" + answer.drift.join("；");
    label.className = answer.ok ? "muted" : "fault";
  } catch (error) {
    label.textContent = error.message;
    label.className = "fault";
  }
}

async function openMaterial(id) {
  const material = await getCrossCheck(id);
  renderMaterial(material);
  byID("cross-status").textContent = "已回读冻结材料 " + id + "（未重新生成，历史对照保持不变）。";
}

export function connectCrossCheck() {
  const form = byID("cross-form");
  const status = byID("cross-status");
  let listGeneration = 0;

  async function refreshList() {
    const generation = ++listGeneration;
    try {
      const answer = await crossChecks();
      if (generation === listGeneration) renderList(answer.items ?? []);
    } catch (error) {
      if (generation === listGeneration) {
        byID("cross-list").replaceChildren(element("p", error.message, "fault"));
      }
    }
  }

  async function open() {
    try {
      await fillShows();
      await refreshList();
    } catch (error) {
      status.textContent = error.message;
    }
  }

  for (const key of ["a", "b"]) {
    byID("cross-show-" + key).addEventListener("change", () => {
      fillSegments(key).catch(error => { status.textContent = error.message; });
    });
  }

  form.addEventListener("submit", event => {
    event.preventDefault();
    const control = form.querySelector("button[type=submit]");
    useButton(control, async () => {
      const elapsedInput = byID("cross-elapsed");
      const elapsed = Number(elapsedInput.value);
      if (!Number.isSafeInteger(elapsed) || elapsed < 0 || elapsed > 86400000) {
        throw new Error("共同经过时间需为 0–86400000 之间的整数毫秒。");
      }
      const payload = {
        title: byID("cross-title").value.trim(),
        elapsed_ms: elapsed,
        a: {
          show_id: byID("cross-show-a").value,
          segment_id: byID("cross-seg-a").value,
        },
        b: {
          show_id: byID("cross-show-b").value,
          segment_id: byID("cross-seg-b").value,
        },
      };
      if (!payload.a.show_id || !payload.a.segment_id || !payload.b.show_id || !payload.b.segment_id) {
        throw new Error("请在两份档中各选一个场次和一段原讲。");
      }
      const material = await createCrossCheck(payload);
      renderMaterial(material);
      await refreshList();
      status.textContent = "已生成并冻结对照材料 " + material.id + "；之后补到的记录不会覆盖这份对照。";
    }, reason => { status.textContent = reason; });
  });

  // First paint is best-effort; the tab open hook also refreshes.
  open().catch(error => { status.textContent = error.message; });
  return {open, refreshList};
}
