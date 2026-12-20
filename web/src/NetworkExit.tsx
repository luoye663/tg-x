import { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useQuery } from "@tanstack/react-query";
import { Network, Plus } from "lucide-react";
import { api, Button, Card, Field, Input, Modal, run, toast, type Config } from "./common";
import { ProxyTest } from "./StorageEditor";

type NodeInfo = {
  Name: string;
  Protocol: string;
  Network: string;
  Security: string;
};
type SavedNode = NodeInfo & { ID: string };
type NodeState = { nodes: SavedNode[]; running: boolean; error: string };

function description(node: NodeInfo) {
  return [node.Protocol, node.Network, node.Security].filter(Boolean).join(" · ").toUpperCase();
}

export function NetworkExit({ config }: { config: Config }) {
  const initial = config.Exit === "xray" ? config.NodeID : config.Exit || (config.Proxy ? "socks5" : "direct");
  const [exit, setExit] = useState(initial);
  const [editing, edit] = useState<SavedNode | null>();
  const [busy, setBusy] = useState(false);
  const [latency, setLatency] = useState<Record<string, number>>({});
  const { data, error, refetch } = useQuery({
    queryKey: ["nodes", config.Version],
    queryFn: () => api<NodeState>("/nodes"),
    refetchInterval: config.Exit === "xray" ? 5000 : false,
  });
  const nodes = data?.nodes ?? [];
  const selected = nodes.find((node) => node.ID === exit);
  async function test(ID?: string, Link?: string) {
    setBusy(true);
    await run(async () => {
      const result = await api<{ latency: number }>("/nodes/test", { ID, Link });
      if (ID && !Link) setLatency((old) => ({ ...old, [ID]: result.latency }));
      toast(`已通过节点访问 X，耗时 ${result.latency} ms`);
    }, "");
    setBusy(false);
  }
  async function change(ID?: string, body?: { Name: string; Link: string }) {
    if (!body && !confirm("确认删除该节点？")) return;
    setBusy(true);
    await run(async () => {
      await api(ID ? `/nodes/${ID}` : "/nodes", body, !body ? "DELETE" : ID ? "PUT" : "POST");
      if (!body && exit === ID) setExit(initial);
      if (ID) setLatency((old) => {
        const next = { ...old };
        delete next[ID];
        return next;
      });
      edit(undefined);
      await refetch();
    }, body ? "节点已保存" : "节点已删除");
    setBusy(false);
  }
  return (
    <Card className="p-6 space-y-4">
      <div className="row">
        <h2><Network />网络出口</h2>
        {config.Exit === "xray" && data && (
          <span className={"pill " + (data.running ? "completed" : "")}>
            {data.running ? "Xray 运行中" : "Xray 未就绪，正在重试"}
          </span>
        )}
      </div>
      {data?.error && <p role="alert">{data.error}</p>}
      {error && <p role="alert">读取节点失败：{error.message}</p>}
      <Field label="Telegram、X 和网页媒体共用出口">
        <select name="Exit" value={exit} onChange={(event) => setExit(event.target.value)} required>
          <option value="direct">直连</option>
          <option value="socks5">SOCKS5 代理</option>
          {!selected && exit !== "direct" && exit !== "socks5" && <option value={exit}>Xray · 节点未加载</option>}
          {nodes.map((node) => <option key={node.ID} value={node.ID}>Xray · {node.Name}</option>)}
        </select>
      </Field>
      <div hidden={exit !== "socks5"}>
        <Field label="SOCKS5 代理">
          <Input name="Proxy" defaultValue={config.Proxy} required={exit === "socks5"} spellCheck={false} autoComplete="off" placeholder="socks5://host:port" />
        </Field>
        <ProxyTest />
      </div>
      {selected && <Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => test(selected.ID)}>测试所选出口</Button>}
      <small>保存系统设置后切换出口。选择新节点时会先测试访问 X，失败则保留原出口。</small>
      <div className="row">
        <b>Xray 节点</b>
        <Button type="button" size="sm" variant="outline" disabled={busy} onClick={() => edit(null)}><Plus />添加节点</Button>
      </div>
      {nodes.map((node) => (
        <div key={node.ID} className="row flex-wrap gap-2 border-t pt-3">
          <div className="min-w-0 break-all">
            <b>{node.Name}</b>{config.NodeID === node.ID && <span className="pill ml-2">当前出口</span>}
            <small>{description(node)}{latency[node.ID] != null && ` · ${latency[node.ID]} ms`}</small>
          </div>
          <div className="flex gap-1">
            <Button type="button" size="sm" variant="outline" disabled={busy} onClick={() => test(node.ID)}>测试</Button>
            <Button type="button" size="sm" variant="ghost" disabled={busy} onClick={() => edit(node)}>编辑</Button>
            <Button type="button" size="sm" variant="ghost" disabled={busy || node.ID === config.NodeID} onClick={() => change(node.ID)}>删除</Button>
          </div>
        </div>
      ))}
      {editing !== undefined && createPortal(
        <NodeEditor node={editing} busy={busy} close={() => !busy && edit(undefined)} test={test} save={change} />,
        document.body,
      )}
    </Card>
  );
}

function NodeEditor({ node, busy, close, test, save }: {
  node: SavedNode | null;
  busy: boolean;
  close: () => void;
  test: (id?: string, link?: string) => void;
  save: (id: string | undefined, body: { Name: string; Link: string }) => void;
}) {
  const [link, setLink] = useState("");
  const [name, setName] = useState(node?.Name ?? "");
  const [preview, setPreview] = useState<NodeInfo | null>(node);
  const [error, setError] = useState("");
  useEffect(() => {
    setError("");
    setPreview(link ? null : node);
    if (!link) return;
    let current = true;
    const timer = setTimeout(async () => {
      try {
        const info = await api<NodeInfo>("/nodes/parse", { Link: link });
        if (current) setPreview(info);
      } catch (err) {
        if (current) setError((err as Error).message);
      }
    }, 300);
    return () => { current = false; clearTimeout(timer); };
  }, [link, node]);
  return (
    <Modal title={node ? "编辑 Xray 节点" : "添加 Xray 节点"} close={close}>
      <form className="space-y-4" onSubmit={(event) => {
        event.preventDefault();
        event.stopPropagation();
        save(node?.ID, { Name: name.trim(), Link: link });
      }}>
        <Field label="节点名称">
          <Input value={name} onChange={(event) => setName(event.target.value)} placeholder={preview?.Name || "留空自动识别"} />
        </Field>
        <Field label="分享链接">
          <Input type="password" autoComplete="new-password" required={!node} value={link} onChange={(event) => setLink(event.target.value.trim())} placeholder={node ? "留空保留原链接" : "VLESS / VMess / Trojan / SS"} />
        </Field>
        {preview && <small>{description(preview)}</small>}
        {error && <p role="alert">{error}</p>}
        <div className="flex gap-2 justify-end">
          <Button type="button" variant="outline" disabled={busy || !preview} onClick={() => test(node?.ID, link)}>测试连接</Button>
          <Button type="button" variant="ghost" disabled={busy} onClick={close}>取消</Button>
          <Button type="submit" disabled={busy || !preview}>{busy ? "处理中…" : "保存节点"}</Button>
        </div>
      </form>
    </Modal>
  );
}
