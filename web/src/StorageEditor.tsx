import { useState } from "react";
import { Check, PlugZap } from "lucide-react";
import {
  Button,
  Field,
  Input,
  api,
  client,
  run,
  toast,
  type Store,
} from "./common";

export const kinds: Record<string, string> = {
  local: "本地存储",
  smb: "SMB",
  webdav: "WebDAV",
  ftp: "FTP / FTPS",
};

export function StorageEditor({
  store,
  version,
  close,
}: {
  store?: Store;
  version: number;
  close: () => void;
}) {
  const [kind, set] = useState(store?.Type || "local");
  const [tls, security] = useState(store?.TLS || "");
  const [busy, lock] = useState(false);
  const remote = kind !== "local";
  return (
    <form
      onSubmit={async (e) => {
        e.preventDefault();
        const test =
          (e.nativeEvent as SubmitEvent).submitter?.getAttribute("value") ===
          "test";
        const fields = Object.fromEntries(new FormData(e.currentTarget));
        const data = {
          ...fields,
          ID: store?.ID,
          Version: version,
          Type: kind,
          Port: Number(fields.Port || 0),
        };
        lock(true);
        await run(
          async () => {
            if (test) {
              await api("/storages/test", data);
              return;
            }
            await api(
              "/storages" + (store ? "/" + store.ID : ""),
              data,
              store ? "PUT" : "POST",
            );
            await client.invalidateQueries({ queryKey: ["state"] });
            await client.invalidateQueries({ queryKey: ["files"] });
            close();
          },
          test ? "连接、读写和文件操作验证通过" : "存储已保存",
        );
        lock(false);
      }}
    >
      <div className="grid grid-cols-2 gap-4">
        <Field label="存储名称">
          <Input
            name="Name"
            required
            placeholder="家庭 NAS"
            defaultValue={store?.Name}
          />
        </Field>
        <Field label="存储类型">
          <select
            value={kind}
            onChange={(e) => set(e.target.value)}
            disabled={!!store}
          >
            {Object.entries(kinds).map(([k, v]) => (
              <option value={k} key={k}>
                {v}
              </option>
            ))}
          </select>
        </Field>
      </div>
      {!remote ? (
        <Field label="相对路径（使用 . 表示根目录）">
          <Input
            name="Path"
            required
            placeholder="media/movies"
            defaultValue={store?.Path}
          />
        </Field>
      ) : (
        <div key={kind} className="space-y-4">
          {kind === "webdav" ? (
            <Field label="WebDAV 地址">
              <Input
                required
                type="url"
                placeholder="https://nas.example.com/dav/"
                name="URL"
                defaultValue={store?.URL}
              />
            </Field>
          ) : (
            <div className="grid grid-cols-[2fr_1fr] gap-4">
              <Field label="主机地址">
                <Input
                  name="Host"
                  required
                  placeholder="192.168.1.5"
                  defaultValue={store?.Host}
                />
              </Field>
              <Field label="端口">
                <Input
                  type="number"
                  min={1}
                  max={65535}
                  name="Port"
                  placeholder={
                    kind === "smb" ? "445" : tls === "implicit" ? "990" : "21"
                  }
                  defaultValue={store?.Port || ""}
                />
              </Field>
            </div>
          )}
          {kind === "smb" && (
            <div className="grid grid-cols-2 gap-4">
              <Field label="共享名称">
                <Input
                  name="Share"
                  required
                  defaultValue={store?.Share}
                  placeholder="media"
                />
              </Field>
              <Field label="域 / 工作组">
                <Input
                  name="Domain"
                  defaultValue={store?.Domain}
                  placeholder="WORKGROUP"
                />
              </Field>
            </div>
          )}
          {kind === "ftp" && (
            <Field label="连接安全">
              <select
                name="TLS"
                value={tls}
                onChange={(e) => security(e.target.value)}
              >
                <option value="">FTP（明文）</option>
                <option value="explicit">显式 FTPS</option>
                <option value="implicit">隐式 FTPS</option>
              </select>
            </Field>
          )}
          <Field label="远程根目录">
            <Input
              name="Root"
              placeholder="使用 . 表示根目录"
              defaultValue={store?.Root || "."}
            />
          </Field>
          <div className="grid grid-cols-2 gap-4">
            <Field label="用户名">
              <Input
                name="User"
                autoComplete="off"
                defaultValue={store?.User}
              />
            </Field>
            <Field label="密码">
              <Input
                name="Password"
                type="password"
                autoComplete="new-password"
                placeholder={store ? "留空保留原密码" : "可选"}
              />
            </Field>
          </div>
          <small>
            远程连接直接访问服务器。测试会创建工作目录、写入并删除随机测试文件。更换远程位置请新建存储。
          </small>
        </div>
      )}
      <div className="flex justify-end gap-2">
        <Button type="submit" variant="outline" value="test" disabled={busy}>
          <PlugZap />
          测试连接
        </Button>
        <Button type="submit" disabled={busy}>
          <Check />
          {busy ? "正在验证…" : "验证并保存"}
        </Button>
      </div>
    </form>
  );
}
export function ProxyTest({ address }: { address?: string }) {
  const [busy, set] = useState(false);
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      disabled={busy}
      onClick={async (e) => {
        const field = e.currentTarget.form?.elements.namedItem(
          "Proxy",
        ) as HTMLInputElement | null;
        set(true);
        await run(async () => {
          const res = await api<{ message: string }>("/proxy/test", {
            Proxy: field?.value ?? "***",
          });
          toast(res.message);
        }, "");
        set(false);
      }}
    >
      <PlugZap />
      {busy ? "检测中…" : "测试代理连接"}
      {address && " · " + address}
    </Button>
  );
}
