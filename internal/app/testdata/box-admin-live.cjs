// 仅供本机一次性数据库联调使用，业务请求交由相邻工程源码构造和解析。
const assert = require("node:assert/strict");
const { createRequire } = require("node:module");
const root = require("node:path").resolve(
  __dirname,
  "../../../../liyuanci-admin-vue",
);
const local = createRequire(root + "/package.json");
const { BOX_API, BOX_TOKEN, BOX_OP, BOX_ID } = process.env;
async function main() {
  const { build } = await import(local.resolve("vite"));
  const bundle = await build({
    root,
    configFile: false,
    logLevel: "error",
    resolve: { alias: { "@": root + "/src" } },
    build: {
      ssr: root + "/src/services/task-box.ts",
      write: false,
      minify: false,
    },
  });
  const code = (Array.isArray(bundle) ? bundle[0] : bundle).output.find(
    (f) => f.isEntry,
  ).code;
  const { createTaskBoxClient, reviewTypes, pageSize } = await import(
    "data:text/javascript;base64," + Buffer.from(code).toString("base64")
  );

  if (
    !/^http:\/\/(?:127\.0\.0\.1|localhost):\d+\/api\/v1\/?$/u.test(BOX_API) ||
    !BOX_TOKEN
  )
    throw Error("BOX_API 或 BOX_TOKEN 未配置");
  const transport = async (path, init) => {
    const response = await fetch(new URL(path, BOX_API), init);
    if (!response.ok && !(BOX_OP === "blocked" && response.status === 409))
      console.error(path, response.status);
    return response;
  };
  const client = createTaskBoxClient(BOX_TOKEN, () => true, transport);
  const signal = AbortSignal.timeout(30000);
  const key = () => crypto.randomUUID();
  if (["create", "reserve", "blocked"].includes(BOX_OP)) {
    const now = Date.now();
    const start =
      BOX_OP === "reserve"
        ? now + 3600000
        : BOX_OP === "blocked"
          ? now + 10800000
          : now - 3600000;
    const open = BOX_OP === "create" ? now + 21000 : start + 3600000;
    const event = await client.save(
      {
        name: "冬日任务盒",
        description: "联调活动，开盒后查看任务。",
        category: "冬日任务盒",
        tag: "#冬日任务盒",
        kinds: ["运动"],
        starts_at: new Date(start).toISOString(),
        opens_at: new Date(open).toISOString(),
      },
      null,
      key(),
      signal,
    );
    if (BOX_OP === "blocked") {
      await assert.rejects(() => client.toggle(event, key(), signal), {
        status: 409,
        serverErrorCode: "TASK_BOX_ALREADY_ENABLED",
      });
      return event;
    }
    return await client.toggle(event, key(), signal);
  }
  if (!BOX_ID) throw Error("缺少 BOX_ID");
  if (["history", "hidden", "recheck"].includes(BOX_OP)) {
    const history = await client.history(
      BOX_ID,
      1,
      { q: "", completion: "" },
      signal,
    );
    assert.equal(history.total, 1);
    assert.equal(history.logs[0].enabled, BOX_OP === "hidden");
    assert.equal(history.logs[0].config.name, "冬日任务盒");
    const linked = await client.wishes(
      BOX_ID,
      1,
      { q: "周末", completion: "" },
      signal,
    );
    assert.equal(linked.total, 1);
    const item = linked.items[0];
    const detail = await client.wish(BOX_ID, item.id, signal);
    assert.equal(item.tasks, BOX_OP === "hidden" ? 1 : 2);
    assert.equal(detail.tasks, item.tasks);
    if (BOX_OP === "hidden") {
      assert.equal(item.comments, undefined);
    } else {
      assert.equal(item.comments, BOX_OP === "history" ? 3 : 2);
      const tasks = await client.tasks(BOX_ID, item.id, 1, signal);
      assert.equal(tasks.total, 2);
      assert.equal(
        tasks.items.filter((task) => task.feedback).length,
        BOX_OP === "history" ? 1 : 0,
      );
      const thread = tasks.items.find((task) => task.replyCount === 1);
      if (BOX_OP === "history") {
        assert.ok(thread);
        const replies = await client.replies(
          BOX_ID,
          item.id,
          thread,
          1,
          signal,
        );
        assert.equal(replies.total, 1);
      } else assert.equal(thread, undefined);
      const comments = await client.comments(BOX_ID, item.id, 1, signal);
      assert.equal(comments.total, 0);
      for (const completion of ["done", "todo"]) {
        const page = await client.wishes(
          BOX_ID,
          1,
          { q: "", completion },
          signal,
        );
        assert.equal(
          page.total,
          completion === "done" && BOX_OP !== "history" ? 0 : 1,
        );
      }
    }
    return { id: history.event.id };
  }
  if (BOX_OP === "pause") {
    for (let page = 1; ; page++) {
      const data = await client.events(
        page,
        { phase: "collecting", q: "" },
        signal,
      );
      const event = data.items.find((row) => row.id === BOX_ID);
      if (event) return await client.toggle(event, key(), signal);
      if (page * pageSize >= data.total) break;
    }
    throw Error("活动不在收集期");
  }
  if (["approve", "reject", "remove"].includes(BOX_OP)) {
    for (const type of reviewTypes.filter(
      (x) => (x === "report") === (BOX_OP === "remove"),
    )) {
      for (let page = 1; ; page++) {
        const data = await client.reviewsPage(
          page,
          { type, status: "pending" },
          signal,
        );
        const row = data.items.find((item) => item.id === BOX_ID);
        if (row) {
          if (["feedback", "report"].includes(type)) {
            assert.equal(row.images.length, 3);
            for (const image of row.images) {
              const uri = new URL(image.url, BOX_API);
              assert.equal(uri.origin, new URL(BOX_API).origin);
              uri.searchParams.set("variant", "thumbnail");
              const img = await fetch(uri, {
                headers: {
                  "X-Task-Box-Version": "1",
                  Authorization: "Bearer " + BOX_TOKEN,
                },
                redirect: "error",
              });
              assert.equal(img.status, 200);
              assert.match(img.headers.get("content-type"), /^image\//);
              assert.ok((await img.arrayBuffer()).byteLength > 0);
            }
          }
          return client.decide(
            row,
            BOX_OP,
            BOX_OP === "approve" ? "" : "请补充说明",
            key(),
            signal,
          );
        }
        if (page * pageSize >= data.total) break;
      }
    }
    throw Error("未找到对应待审核案件");
  }
  throw Error("未知操作");
}
main()
  .then((value) => console.log(JSON.stringify(value)))
  .catch((error) => {
    console.error(
      error.name,
      error.message,
      error.status,
      error.serverErrorCode,
    );
    process.exitCode = 1;
  });
