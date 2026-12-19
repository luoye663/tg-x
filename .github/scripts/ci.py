"""选择普通 CI 的检查项，并核对手动发布可以复用的测试结果。"""

import json
import os
import subprocess
import sys
import time
from pathlib import Path

FULL = {"backend", "integration", "image"}


def select_jobs(paths):
    jobs = set()
    for path in paths:
        if path.startswith("docs/") or path.endswith(".md"):
            continue
        if path.endswith(".go"):
            jobs.update(("backend", "integration"))
        elif path.startswith(("web/src/", "web/public/", "web/tests/")) or path == "web/index.html":
            jobs.add("integration")
        else:
            # 依赖、工作流、构建配置以及新类型的文件都走完整检查。
            return FULL
    return jobs


def api(path):
    return json.loads(subprocess.check_output(
        ["gh", "api", f"repos/{os.environ['GITHUB_REPOSITORY']}/actions/{path}"],
        timeout=20,
    ))


def push_run(query):
    runs = api(f"workflows/ci.yml/runs?branch=main&event=push&per_page=1&{query}")
    return next(iter(runs["workflow_runs"]), None)


def changed_jobs():
    event = os.environ["GITHUB_EVENT_NAME"]
    if event == "workflow_dispatch":
        # 发布任务会单独构建、验证带版本号的镜像。
        return FULL - {"image"}
    payload = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    head = os.environ["GITHUB_SHA"]
    if event == "pull_request":
        # checkout 检出的是合并结果，与目标分支比较可排除目标分支自身的改动。
        base = payload["pull_request"]["base"]["sha"]
    elif event == "push" and payload.get("before", "").strip("0"):
        # 连续推送可能取消前一次 CI，从上次通过的提交开始比较，避免遗漏未验证的代码。
        previous = push_run("status=success")
        if not previous:
            return FULL
        base = previous["head_sha"]
        if base == head or subprocess.call(["git", "merge-base", "--is-ancestor", base, head]):
            return FULL
    else:
        return FULL
    # 重命名同时检查新旧路径，-z 保留文件名中的换行等字符。
    diff = subprocess.check_output(["git", "diff", "--no-renames", "--name-only", "-z", base, head])
    return select_jobs(os.fsdecode(diff).split("\0")[:-1])


def reusable(sha):
    run = push_run(f"head_sha={sha}")
    deadline = time.monotonic() + 600
    while run and run["head_sha"] == sha and run["event"] == "push" and run["head_branch"] == "main":
        if run["status"] == "completed":
            if run["conclusion"] != "success":
                return False
            # 文档和纯前端提交也能通过 CI，必须确认发布需要的任务实际执行成功。
            jobs = api(f"runs/{run['id']}/jobs?filter=latest&per_page=100")["jobs"]
            passed = {job["name"] for job in jobs if job["conclusion"] == "success"}
            return {"checks", "backend", "integration"} <= passed
        if time.monotonic() >= deadline:
            return False
        print(f"等待 CI #{run['id']} 完成", flush=True)
        time.sleep(15)
        run = api(f"runs/{run['id']}")
    return False


def outputs(mode):
    try:
        if mode == "reuse":
            return {"reuse": reusable(os.environ["GITHUB_SHA"])}
        jobs = changed_jobs()
    except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError) as error:
        print(f"::warning::无法确认变更或历史 CI 结果，将执行完整检查。{error}")
        if mode == "reuse":
            return {"reuse": False}
        jobs = FULL
    return {key: key in jobs for key in sorted(FULL)}


if __name__ == "__main__":
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        for key, value in outputs(sys.argv[1]).items():
            line = f"{key}={str(value).lower()}"
            print(line)
            print(line, file=output)
