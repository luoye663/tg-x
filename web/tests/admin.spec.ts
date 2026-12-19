import { test, expect } from "@playwright/test";
test("初始化、添加白名单、管理外部文件和移动端导航", async ({ page }, info) => {
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));
  const button = (name: string) =>
    page.getByRole("button", { name, exact: true });
  const nav = (name: string) =>
    page.locator("nav").getByText(name, { exact: true }).click();
  let latest = "v1.10.0";
  await page.route("**/api/v1/version", (route) =>
    route.fulfill({
      json: {
        current: "v1.9.0",
        latest,
        releaseUrl: latest && "https://github.com/luoye663/tg-x/releases/tag/" + latest,
        updateAvailable: Boolean(latest),
      },
    }),
  );
  await page.goto("/");
  await page.getByLabel("初始化密钥").fill("playwright-local-only");
  await page.getByLabel("管理员密码").fill("secure-test-password");
  await page.screenshot({ path: info.outputPath("login.png") });
  await button("创建并进入控制台").click();
  await expect(page.getByText("实时更新")).toBeVisible();
  await expect(page.getByText("v1.9.0", { exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: /有新版本.*v1.10.0/ })).toHaveAttribute(
    "href", "https://github.com/luoye663/tg-x/releases/tag/v1.10.0",
  );
  await page.screenshot({ path: info.outputPath("dashboard.png") });
  await page.setViewportSize({ width: 1280, height: 720 });
  await expect(page.getByRole("link", { name: /有新版本/ })).toBeInViewport({ ratio: 1 });
  for (const width of [1366, 1920, 2560, 3440]) {
    await page.setViewportSize({ width, height: 864 });
    const layout = await page.evaluate(() => {
      const main = document.querySelector("main")!;
      const rect = main.getBoundingClientRect();
      return {
        left:
          rect.left -
          document.querySelector("nav")!.getBoundingClientRect().right,
        right: innerWidth - rect.right,
        gutter: parseFloat(getComputedStyle(main).paddingLeft),
        overflow: document.documentElement.scrollWidth - innerWidth,
      };
    });
    expect(layout.left).toBe(0);
    expect(layout.right).toBe(0);
    expect(layout.gutter).toBeLessThanOrEqual(40);
    expect(layout.overflow).toBeLessThanOrEqual(0);
  }
  await page.setViewportSize({ width: 1366, height: 864 });
  await nav("系统设置");
  const proxy = page.getByLabel(/SOCKS5 代理/);
  const address = "socks5://127.0.0.1:10808";
  const hash = page.getByLabel("API Hash", { exact: true });
  const token = page.getByLabel("Bot Token", { exact: true });
  await expect(hash).toHaveJSProperty("type", "password");
  await expect(token).toHaveJSProperty("type", "password");
  await hash.fill("test-value");
  await button("显示 API Hash").click();
  await expect(hash).toHaveJSProperty("type", "text");
  await expect(hash).toHaveValue("test-value");
  await expect(token).toHaveJSProperty("type", "password");
  await button("隐藏 API Hash").click();
  await expect(hash).toHaveJSProperty("type", "password");
  await hash.fill("");
  await button("显示 Bot Token").click();
  await expect(token).toHaveJSProperty("type", "text");
  const titleLimit = page.getByLabel("X 标题最大长度（字符）");
  await expect(titleLimit).toHaveValue("40");
  await titleLimit.fill("25");
  await expect(page.getByLabel("轻量解析无结果时启动 Chromium")).toBeChecked();
  await expect(page.getByLabel("图片", { exact: true })).not.toBeChecked();
  await page.getByLabel("浏览器最大并发").fill("2");
  await page.getByLabel("自动重试次数").fill("0");
  await page.getByLabel("重试间隔（秒）").fill("45");
  await proxy.fill(address);
  await page.route("**/proxy/test", (route) =>
    route.fulfill({ json: { message: "测试成功" } }),
  );
  const probe = page.waitForRequest("**/proxy/test");
  await button("测试代理连接").click();
  expect((await probe).postDataJSON()).toEqual({ Proxy: address });
  await page.unroute("**/proxy/test");
  await page.getByLabel("分组保存").selectOption("off");
  await button("保存设置").click();
  await expect(page.getByText("配置已保存")).toBeVisible();
  await page.reload();
  await expect(titleLimit).toHaveValue("25");
  await expect(page.getByLabel("浏览器最大并发")).toHaveValue("2");
  await expect(proxy).toHaveValue(address);
  await expect(proxy).toHaveJSProperty("type", "text");
  await expect(token).toHaveJSProperty("type", "password");
  await expect(page.getByLabel("自动重试次数")).toHaveValue("0");
  await expect(page.getByLabel("重试间隔（秒）")).toHaveValue("45");
  await page.getByTitle("退出登录").click();
  await page.getByLabel("管理员密码").fill("secure-test-password");
  await button("登录").click();
  await expect(proxy).toHaveValue(address);
  await proxy.fill("");
  const saved = page.waitForResponse((res) =>
    res.url().endsWith("/settings") && res.request().method() === "PUT",
  );
  await button("保存设置").click();
  expect((await saved).ok()).toBeTruthy();
  await expect(proxy).toHaveValue("");
  await nav("存储管理");
  await button("添加存储目录").click();
  await page.getByLabel("存储名称").fill("收藏");
  await page.getByPlaceholder("media/movies").fill("saved");
  await button("验证并保存").click();
  await expect(page.getByText("收藏", { exact: true })).toBeVisible();
  await nav("用户管理");
  await button("添加用户").click();
  await page.getByLabel("Telegram 数字 ID").fill("10001");
  await page.getByLabel("收藏", { exact: true }).check();
  await page.getByLabel("文件命名").selectOption("caption");
  await page.getByRole("combobox", {name:"下载前"}).selectOption("ask");
  await page.getByLabel("分组保存").selectOption("on");
  await button("保存授权").click();
  await expect(page.getByText("10001")).toBeVisible();
  await button("编辑").click();
  await expect(page.getByLabel("文件命名")).toHaveValue("caption");
  await expect(page.getByLabel("分组保存")).toHaveValue("on");
  await button("关闭").click();
  await button("X 账号").click();
  await expect(page.getByText("未绑定", { exact: true })).toBeVisible();
  const cookie = page.getByLabel("X Cookie");
  await cookie.fill("auth_token=local-test-only");
  await button("保存并验证").click();
  await expect(page.getByText("Cookie 缺少 ct0")).toBeVisible();
  await cookie.fill(
    "Cookie: other=ignored; auth_token=one; auth_token=two; ct0=test-only",
  );
  await button("保存并验证").click();
  await expect(page.getByText(/存在多份不同/)).toBeVisible();
  const verifyRoute = "**/users/10001/x/verify";
  let checks = 0;
  await page.route(verifyRoute, (route) =>
    route.fulfill({
      json:
        ++checks === 1
          ? {
              Bound: true,
              Status: "未能验证",
              Detail: "X 拒绝访问（HTTP 403）",
            }
          : { Bound: true, Status: "已验证", Username: "demo" },
    }),
  );
  await cookie.fill(
    "Cookie: other=ignored; auth_token=local-test-only; ct0=test-only",
  );
  const upload = page.waitForRequest(
    (req) => req.method() === "PUT" && req.url().endsWith("/10001/x"),
  );
  await button("保存并验证").click();
  expect((await upload).postData()).not.toContain("ignored");
  await expect(cookie).toHaveValue("");
  await expect(page.getByText(/X 拒绝访问/)).toBeVisible();
  await button("重新验证").click();
  await expect(page.getByText("已验证 · @demo")).toBeVisible();
  await button("导入文件").click();
  await page.locator("input[type=file]").setInputFiles({
    name: "cookies.txt",
    mimeType: "text/plain",
    buffer: Buffer.from(
      "# Netscape HTTP Cookie File\n.x.com\tTRUE\t/\tTRUE\t0\tauth_token\tlocal-test-only\n.x.com\tTRUE\t/\tTRUE\t0\tct0\ttest-only\n",
    ),
  });
  await button("保存并验证").click();
  await expect.poll(() => checks).toBe(3);
  await expect(page.getByText("已验证 · @demo")).toBeVisible();
  await page.unroute(verifyRoute);
  page.once("dialog", (d) => d.accept());
  await button("解除绑定").click();
  await expect(page.getByText("未绑定", { exact: true })).toBeVisible();
  await button("关闭").click();
  await test.step("网页媒体选择与画质", async () => {
    const picker = await page.context().newPage();
    const state = await (await page.request.get("/api/v1/state")).json();
    const web = {
      Title: "视频合集", Version: 1, Page: 0, CanDeep: true,
      Candidates: ["第一集", "第二集"].map((Name) => ({
        Key: Name, Name, Kind: "视频", Format: "HLS", Heights: [1080, 720],
        Height: 0, Selected: false, Size: 0, Duration: 60,
      })),
    };
    const job = {
      ID: 18, Source: "Web", State: "media_select", Web: web, User: 10001,
      Items: [], Target: state.config.Stores[0], Created: 1, Next: 2000000000,
      Bytes: 0, Finished: 0, Attempts: 0,
    };
    await picker.route("**/api/v1/events", (route) => route.abort());
    await picker.route("**/api/v1/state", (route) => route.fulfill({ json: { ...state, tasks: [job] } }));
    await picker.route("**/tasks/18/media", (route) => {
      const { Action, Version, Index, Height } = route.request().postDataJSON();
      expect(Version).toBe(web.Version++);
      if (Action === "toggle") web.Candidates[Index].Selected = true;
      if (Action === "quality") web.Candidates[Index].Height = Height;
      if (Action === "confirm") job.State = "queued";
      return route.fulfill({ json: true });
    });
    await picker.goto("/#tasks");
    await picker.getByRole("button", { name: "选择媒体" }).click();
    await expect(picker.getByText("下载选中 (0)")).toBeDisabled();
    await picker.getByLabel(/第二集/).click();
    await expect(picker.getByText("下载选中 (1)")).toBeEnabled();
    await picker.getByLabel("媒体 2 画质").selectOption("720");
    await expect(picker.getByLabel("媒体 2 画质")).toHaveValue("720");
    await picker.getByText("下载选中 (1)").click();
    await expect(picker.getByText("下载选中 (1)")).toHaveCount(0);
    expect(web.Candidates.map((item) => item.Selected)).toEqual([false, true]);
    await picker.close();
  });
  await page.evaluate(() => localStorage.setItem("fileStore", "deleted"));
  await nav("文件管理");
  await expect(page.getByLabel("切换存储")).toHaveValue("");
  await expect.poll(() => page.evaluate(() => localStorage.getItem("fileStore"))).toBeNull();
  await page.locator("input[type=file]").setInputFiles({
    name: "notes.txt",
    mimeType: "text/plain",
    buffer: Buffer.from("TG-X 预览测试"),
  });
  await expect(page.locator(".thumb").first()).toBeVisible();
  await page.getByLabel("全选").check();
  await expect(page.getByLabel("选择 notes.txt")).toBeChecked();
  await button("切换视图").click();
  await expect(page.locator("table.file-list")).toBeVisible();
  await expect(page.getByLabel("选择 notes.txt")).toBeChecked();
  await page.getByLabel("全选").uncheck();
  await page.getByLabel("选择 notes.txt").check();
  await expect(page.getByLabel("全选")).toHaveJSProperty("indeterminate", true);
  await page.screenshot({ path: info.outputPath("list.png") });
  await button("取消选择").click();
  await button("切换视图").click();
  await button("notes.txt").click();
  await expect(page.getByText("TG-X 预览测试")).toBeVisible();
  await button("关闭").click();
  await page.getByLabel("选择 notes.txt").check();
  await button("删除").click();
  await button("确认移入回收站").click();
  await expect(button("notes.txt")).toHaveCount(0);
  await nav("回收站");
  await button("恢复").click();
  await expect(page.getByText("回收站为空")).toBeVisible();
  await nav("文件管理");
  await expect(button("notes.txt")).toBeVisible();
  await page.getByLabel("选择 notes.txt").check();
  await button("删除").click();
  await button("确认移入回收站").click();
  await expect(button("notes.txt")).toHaveCount(0);
  await nav("回收站");
  await button("清空回收站").click();
  await button("确认永久删除").click();
  await expect(page.getByText("回收站为空")).toBeVisible();
  if (process.env.TGX_REMOTE_TEST === "1") {
    await nav("存储管理");
    await button("添加存储目录").click();
    await page.getByRole("combobox",{name:"存储类型"}).selectOption("webdav");
    await page.getByLabel("存储名称").fill("远程收藏");
    await page.getByLabel("WebDAV 地址").fill("http://127.0.0.1:29178/");
    await page.getByLabel("远程根目录").fill("browser-" + Date.now());
    await page.getByLabel("用户名").fill("tester");
    await page.getByLabel("密码", { exact: true }).fill("Demo12345");
    await page.screenshot({ path: info.outputPath("store.png") });
    await button("测试连接").click();
    await expect(page.getByText("连接、读写和文件操作验证通过")).toBeVisible({
      timeout: 12000,
    });
    await button("验证并保存").click();
    await expect(page.getByText("远程收藏", { exact: true })).toBeVisible();
    await nav("文件管理");
    await page
      .getByLabel("切换存储")
      .selectOption({ label: "远程收藏 · WEBDAV" });
    const store = page.getByLabel("切换存储");
    const selected = await store.inputValue();
    await nav("回收站");
    await nav("文件管理");
    await expect(store).toHaveValue(selected);
    await page.reload();
    await expect(store).toHaveValue(selected);
    await page
      .locator("input[type=file]")
      .setInputFiles({
        name: "remote.txt",
        mimeType: "text/plain",
        buffer: Buffer.from("远程测试文件"),
      });
    await button("remote.txt").click();
    await expect(page.getByText("远程测试文件")).toBeVisible();
    await button("关闭").click();
  }
  if (process.env.TGX_LIVE_X === "1") {
    test.setTimeout(150000);
    await page.goto("/#tasks");
    const post = async () => {
      await button("新建任务").click();
      await page
        .getByLabel("X / Twitter 帖子链接")
        .fill("https://x.com/i/status/1623274856664948736");
      await button("开始下载").click();
      await button("选择名称").click({ timeout: 60000 });
      await page.getByPlaceholder("自定义名称，无需扩展名").fill("测试样本");
      await page.screenshot({ path: info.outputPath("naming.png") });
      await button("使用自定义名称").click();
    };
    await post();
    await expect
      .poll(
        async () => {
          const tasks = await (await page.request.get("/api/v1/tasks")).json();
          return tasks[0]?.State;
        },
        { timeout: 60000 },
      )
      .toBe("completed");
    await nav("下载记录");
    await page.getByRole("button", { name: "3/3 个文件" }).click();
    await expect(page.getByText(/测试样本_01.mp4/).first()).toBeVisible();
    await page.goto("/#tasks");
    await post();
    await button("选择处理方式").click({ timeout: 60000 });
    await expect(page.getByText(/发现重复文件/)).toBeVisible();
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByText("已存在", { exact: true })).toHaveCount(3);
    await expect(dialog.getByText(/第 0 次尝试/)).toHaveCount(0);
    await page.screenshot({ path: info.outputPath("duplicate.png") });
    await button("跳过下载").click();
    await expect(button("选择处理方式")).toHaveCount(0);
  }
  await page.setViewportSize({ width: 390, height: 844 });
  await button("导航").click();
  await expect(page.getByText("有新版本")).toBeVisible();
  latest = "";
  await page.reload();
  await button("导航").click();
  await expect(page.getByText("暂时无法获取")).toBeVisible();
  await expect(page.getByText("v1.9.0", { exact: true })).toBeVisible();
  await nav("仪表盘");
  await expect(page.locator("h1")).toHaveText("仪表盘");
  await page.screenshot({
    path: info.outputPath("mobile.png"),
    fullPage: true,
  });
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(390);
  expect(errors).toEqual([]);
});
