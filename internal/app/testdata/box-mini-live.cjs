// 仅供本机一次性数据库联调使用，业务请求交由相邻工程源码构造和解析。
const fs = require("node:fs");
const path = require("node:path");
const assert = require("node:assert/strict");
const { createRequire } = require("node:module");
const { randomUUID } = require("node:crypto");
const root = path.resolve(__dirname, "../../../../liyuanci-miniprogram-uniapp");
const local = createRequire(path.join(root, "package.json"));
const ts = local("typescript");
const {
  BOX_API: base,
  BOX_TOKEN: token,
  BOX_OP: op,
  BOX_WISH: wish,
  BOX_ID: target,
  BOX_IMAGES: images,
  BOX_EVENT: eventId,
} = process.env;
assert.match(base, /^http:\/\/127\.0\.0\.1:\d+\/api\/v1$/);
const modules = new Map();
function load(name, source = path.join(root, "src")) {
  if (name === "@/config")
    return { config: { isDev: true, apiBaseUrl: base, useMock: false } };
  if (!name.startsWith("@/") && !name.startsWith(".")) return local(name);
  const file = (
    name.startsWith("@/")
      ? path.join(root, "src", name.slice(2))
      : path.resolve(source, name)
  ).replace(/(\.ts)?$/, ".ts");
  if (modules.has(file)) return modules.get(file);
  const m = { exports: {} };
  modules.set(file, m.exports);
  const code = ts.transpileModule(fs.readFileSync(file, "utf8"), {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
    },
  }).outputText;
  new Function("exports", "module", "require", code)(m.exports, m, (k) =>
    load(k, path.dirname(file)),
  );
  return m.exports;
}
let response;
globalThis.uni = {
  $emit() {},
  async uploadFile(opts) {
    try {
      assert.equal(opts.url, base + "/task-box-feedback-images");
      assert.equal(opts.header["X-Task-Box-Version"], "1");
      const data = new FormData();
      for (const [key, val] of Object.entries(opts.formData))
        data.append(key, val);
      data.append(
        "file",
        new Blob([fs.readFileSync(opts.filePath)], { type: "image/png" }),
        "test.png",
      );
      const res = await fetch(opts.url, {
        method: "POST",
        headers: opts.header,
        body: data,
        redirect: "error",
      });
      opts.success({ statusCode: res.status, data: await res.text() });
    } catch {
      opts.fail({ errMsg: "upload failed" });
    }
  },
  async request(opts) {
    try {
      assert.equal(opts.header["X-Task-Box-Version"], "1");
      const r = await fetch(opts.url, {
        method: opts.method || "GET",
        headers: opts.header,
        body: opts.data ? JSON.stringify(opts.data) : undefined,
        redirect: "error",
      });
      response = await r.json();
      opts.success({
        statusCode: r.status,
        data: response,
        header: Object.fromEntries(r.headers),
      });
    } catch (e) {
      opts.fail({ errMsg: "transport failed" });
    }
  },
};
async function run() {
  const api = load("@/api/task-box");
  if (token) load("@/utils/session").session.setToken(token);
  const { revealed } = load("@/utils/task-box");

  const wishes = load("@/api/wishes");
  if (op === "archiveSealed" || op === "archiveOpened") {
    const history = await api.boxEventHistory(1);
    const item = history.items.find((row) => row.id === eventId);
    const detail = await api.readBoxEvent(eventId);
    if (op === "archiveSealed") {
      assert.equal(item, undefined);
      assert.equal(detail, undefined);
    } else {
      assert.equal(item?.phase, "closed");
      assert.equal(detail?.id, eventId);
      const page = await wishes.listWishes(false, {
        task_box_event_id: eventId,
      });
      assert.ok(page.items.some((row) => row.id === wish));
    }
    return { id: eventId };
  }
  const signer = {
    identity: {
      mode: "semi",
      dictionary_version: 1,
      tags: { campus: "wushan" },
    },
    expected_profile_version: 1,
  };
  if (op === "publish") {
    const [e] = await api.boxEvents();
    const input = {
      title: "周末",
      body: "给我的周末出个任务",
      campus: "wushan",
      category: "task_box",
      task_box_event_id: e.id,
      expected_task_box_event_version: e.version,
    };
    const draft = await wishes.createWish(input, randomUUID());
    const edited = await wishes.updateWish(
      draft,
      { ...input, body: "给我的周末出个运动任务" },
      false,
      randomUUID(),
    );
    const home = await api.myBoxHome();
    assert.equal(home.box.wish_id, draft.id);
    assert.equal(home.can_create, false);
    await wishes.submitWishReview(edited, randomUUID());
    return draft;
  }
  if (op === "send") {
    const plaza = await wishes.listWishes(false, {
      task_box_event_id: eventId,
    });
    assert.ok(plaza.items.some((item) => item.id === wish));
    const detail = await wishes.getWish(wish);
    assert.equal(detail.public.task_box_event_id, eventId);

    const categories = await api.boxCategories("冬日");
    assert.ok(categories.items.some((row) => row.name === "冬日任务盒"));
    const [event] = await api.boxEvents();
    assert.equal(event.id, eventId);
    const key = randomUUID();
    const receipt = await api.sendTask(
      wish,
      event,
      detail.version,
      "运动",
      "一起去操场走两圈",
      signer.identity,
      signer.expected_profile_version,
      key,
    );
    assert.equal((await api.resolveTask(wish, key)).id, receipt.id);
    return { id: receipt.id };
  }
  const detail = await api.readTasks(
    wish,
    eventId,
    op === "feedback" || op === "rejected",
    1,
    false,
  );
  if (op === "editSealed") {
    const card = await api.myBoxCard(target, wish, eventId);
    const key = randomUUID();
    await api.editMyCard(card, "一起去操场走三圈", key);
    const receipt = await api.resolveCardEdit(target, key);
    assert.equal(receipt.id, target);
    const edited = await api.myBoxCard(target, wish, eventId);
    assert.equal(edited.revision, card.revision + 1);
    assert.equal(edited.body, "一起去操场走三圈");
    const page = await api.readTasks(wish, eventId, false, 1, false);
    assert.equal(page.task_count, 0);
    assert.equal(page.quota.used, 2);
    assert.equal(page.sealed_cards.length, 0);
    return receipt;
  }
  if (op === "sealed") {
    assert.equal(revealed(detail.event.phase), false);
    assert.equal(detail.items.length, 0);
    assert.equal(response.data.items.length, 0);
    assert.equal(response.data.total, undefined);
    assert.equal(response.data.task_count, 1);
    assert.equal(response.data.sealed_cards.length, 1);
    assert.deepEqual(Object.keys(response.data.sealed_cards[0]).sort(), [
      "kind",
      "label",
    ]);
    assert.equal(response.data.sealed_cards[0].kind, "运动");
    assert.equal(response.data.legacy_sealed_count, 0);
    assert.equal(response.data.completed_count, undefined);
    assert.equal(detail.mine.length, target ? 2 : 0);
    const rawMine = response.data.mine;
    if (target) {
      assert.equal(detail.quota.remaining, 0);
      const card = await api.myBoxCard(target, wish, eventId);
      assert.equal(card.body, "一起去操场走两圈");
      const history = await api.myBoxes("sender", eventId, 1);
      assert.deepEqual(
        history.items.map((row) => row.ordinal),
        [2, 1],
      );
      assert.ok(history.items.every((row) => !row.task));
    }
    for (const row of rawMine)
      assert.deepEqual(Object.keys(row).sort(), [
        "id",
        "sealed_preview_version",
        "status",
        "version",
      ]);
    return {
      sealed: true,
      mine: detail.mine.length,
      phase: detail.event.phase,
    };
  }
  assert.ok(revealed(detail.event.phase));
  if (op === "feedback") {
    const task = detail.items.find((row) => row.id === target);
    assert.ok(task);
    const photoIDs = [];
    for (let i = 0; i < 3; i++) {
      const receipt = await api.uploadFeedback(
        path.join(images, i + ".png"),
        task,
        randomUUID(),
        { active: () => true, recovery: {} },
      );
      photoIDs.push(receipt.id);
    }
    return api.runBoxCommand(
      api.taskCommand(
        "feedback",
        task,
        randomUUID(),
        "完成了两圈，傍晚的操场特别舒服。",
        photoIDs,
      ),
    );
  }
  const row = detail.items.find((t) => t.id === target);
  assert.equal(detail.task_count, 2);
  if (op === "reply")
    return api.runBoxCommand(
      api.taskCommand("reply", row, randomUUID(), "加油", [], signer),
    );
  if (op === "withdrawReply")
    return api.runBoxCommand(
      api.taskCommand("withdrawReply", row.replies[0], randomUUID()),
    );
  if (op === "rejected") {
    assert.equal(row.feedback.reason, "请补充说明");
    return { id: row.id };
  }
  if (op === "pending" || op === "removed") {
    assert.equal(detail.completed_count, 0);
    assert.ok(!row.feedback);
    return { id: row.id };
  }
  if (op === "report")
    return api.runBoxCommand(
      api.taskCommand("report", row.feedback, randomUUID(), "请复核"),
    );
  if (op === "completed") {
    assert.equal(detail.completed_count, 1);
    assert.equal(detail.items.flatMap((t) => t.replies).length, 1);
    const done = detail.items.filter(
      (task) => task.feedback?.status === "approved",
    );
    assert.equal(done.length, 1);
    assert.equal(done[0].feedback.image_ids.length, 3);
    assert.equal(done[0].label, "出题人");
    const own = await api.myBoxes("owner", eventId, 1);
    const sent = await api.myBoxes("sender", eventId, 1);
    assert.ok(
      [...own.items, ...sent.items].some((row) => row.wish_id === wish),
    );
    return {
      id: done[0].id,
      completed: done.length,
      owner: own.items.length,
      sender: sent.items.length,
      total: detail.total,
    };
  }
  throw Error("unknown operation");
}
run()
  .then((r) => console.log(JSON.stringify(r)))
  .catch((e) => {
    console.error(
      JSON.stringify({
        message: e.message,
        status: e.statusCode,
        code: e.error_code,
        request: e.request_id,
      }),
    );
    process.exitCode = 1;
  });
