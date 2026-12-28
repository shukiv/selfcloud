import {
  Alert,
  Button,
  Empty,
  Popconfirm,
  Space,
  Switch,
  Table,
  Tooltip,
  Typography,
} from "antd";
import { useEffect, useRef, useState } from "react";
import { Pencil, Plus, Trash2 } from "lucide-react";
import { MountService, type Mount, type MountState, type Space as SpaceModel } from "./bindings";
import { elideMountLocation, fillCount, pendingUploadsCount } from "./viewModels";
import { errorText } from "./errorText";

type Words = Record<string, string>;

/** The words a failed Remove shows: a pendingUploads:<n> code becomes a sentence, never the raw code. */
export function removeFailureText(error: unknown, t: Words): string {
  const text = errorText(error, t["error.unknown"]);
  const waiting = pendingUploadsCount(text);
  return waiting === null ? text : fillCount(t.removePending, waiting);
}

/** Lines under a mounted drive's name: waiting files, files that need the user, the last note. */
export function PendingInfo({ t, state }: { t: Words; state?: MountState }) {
  if (!state) return null;
  const notes = state.Notes ?? [];
  const blockedFiles = (state.Files ?? []).filter((file) => file.Blocked);
  return (
    <div className="mount-pending">
      {state.ReadOnly ? <div><Typography.Text type="warning">{t.readOnlyNoIdentity}</Typography.Text></div> : null}
      {state.Pending > 0 ? <div>{fillCount(t.filesWaiting, state.Pending)}</div> : null}
      {state.Blocked > 0 ? (
        <Tooltip
          title={
            <div style={{ whiteSpace: "pre-line" }}>
              {blockedFiles.map((file) => `${file.Path}${file.Reason ? `: ${file.Reason}` : ""}`).join("\n")}
            </div>
          }
        >
          <div><Typography.Text type="warning">{fillCount(t.filesAttention, state.Blocked)}</Typography.Text></div>
        </Tooltip>
      ) : null}
      {notes.length > 0 ? (
        <Tooltip title={<div style={{ whiteSpace: "pre-line" }}>{notes.join("\n")}</div>}>
          <div><Typography.Text type="secondary" style={{ fontSize: 12 }}>{notes[notes.length - 1]}</Typography.Text></div>
        </Tooltip>
      ) : null}
    </div>
  );
}

function MountLocation({ location }: { location: string }) {
  const ref = useRef<HTMLSpanElement>(null);
  const [maxChars, setMaxChars] = useState(12);

  useEffect(() => {
    const element = ref.current;
    if (!element) return;

    const update = () => {
      const style = window.getComputedStyle(element);
      const canvas = document.createElement("canvas");
      const context = canvas.getContext("2d");
      if (!context) return;
      context.font = style.font;
      let capacity = location.length;
      while (
        capacity > 1 &&
        context.measureText(elideMountLocation(location, capacity)).width > element.clientWidth
      ) {
        capacity -= 1;
      }
      setMaxChars(capacity);
    };

    update();
    const observer = new ResizeObserver(update);
    observer.observe(element);
    return () => observer.disconnect();
  }, [location]);

  return (
    <span className="mount-location" dir="ltr" title={location} ref={ref}>
      {elideMountLocation(location, maxChars)}
    </span>
  );
}

interface Props {
  t: Words;
  mounts: Mount[];
  states: Record<string, MountState | undefined>;
  availability: [boolean, string];
  refresh: () => Promise<void>;
  add: () => Promise<void>;
  edit: (mount: Mount) => Promise<void>;
  msg: { error: (text: string) => void };
}

export default function MountsTable({
  t,
  mounts,
  states,
  availability,
  refresh,
  add,
  edit,
  msg,
}: Props) {
  const [busy, setBusy] = useState<string | null>(null);
  const [spaces, setSpaces] = useState<SpaceModel[]>([]);
  useEffect(() => {
    void MountService().Spaces().then((items: SpaceModel[] | null) => setSpaces(items ?? [])).catch(() => setSpaces([]));
  }, [mounts.length]);
  const toggle = async (id: string, mounted: boolean) => {
    setBusy(id);
    try {
      if (mounted) await MountService().Unmount(id);
      else await MountService().Mount(id);
      await refresh();
    } catch (error) {
      const text = errorText(error, t["error.unknown"]);
      if (text !== "staleMount" && text !== "serverNotAnswering") msg.error(t[text] ?? text);
    } finally { setBusy(null); }
  };
  const remove = async (id: string) => {
    try {
      await MountService().Remove(id);
      await refresh();
    } catch (error) {
      msg.error(removeFailureText(error, t));
    }
  };

  const cleanStale = async (id: string) => {
    setBusy(id);
    try {
      await MountService().CleanupStale(id);
      await refresh();
    } catch (error) {
      const text = errorText(error, t["error.unknown"]);
      msg.error(t[text] ?? text);
    } finally { setBusy(null); }
  };

  const errorFor = (mount: Mount) => {
    const error = states[mount.id]?.Err;
    if (!error) return "";
    const message = error === "Permission denied while mounting this folder" ? t.permissionDenied : t[error] ?? error;
    return error === "Permission denied while mounting this folder" ? `${mount.name}: ${message}` : message;
  };
  const errorRows = mounts.filter((mount) => Boolean(states[mount.id]?.Err));

  const columns = [
    {
      title: t.what,
      dataIndex: "what",
      width: "28%",
      render: (_: string, mount: Mount) => (
        <>
          <span className="mount-what">
            {mount.what === "drive" ? t.drive : spaces.find((space) => space.ID === mount.folder_id)?.Name ?? t.folder}
          </span>
          <PendingInfo t={t} state={states[mount.id]} />
        </>
      ),
    },
    {
      title: t.where,
      width: "30%",
      render: (_: unknown, mount: Mount) => {
        const location = mount.letter || mount.path || mount.name;
        return <MountLocation location={location} />;
      },
    },
    {
      title: t.status,
      width: "16%",
      render: (_: unknown, mount: Mount) => {
        const state = states[mount.id];
        const mounted = availability[0] && (state?.Mounted ?? false);
        const waiting = mounted ? state?.Pending ?? 0 : 0;
        return (
          <div className="mount-status">
            <Tooltip title={mounted ? t.mounted : t.notMounted}>
              <Popconfirm
                title={fillCount(t.unmountPending, waiting)}
                okText={t.unmountOk}
                cancelText={t.cancel}
                disabled={waiting === 0}
                onConfirm={() => void toggle(mount.id, true)}
              >
                <Switch
                  checked={mounted}
                  loading={busy === mount.id}
                  disabled={!availability[0] || busy !== null}
                  aria-label={(mounted ? t.mountedAria : t.notMountedAria).replace("{name}", mount.name)}
                  onChange={(checked) => {
                    if (waiting === 0) void toggle(mount.id, !checked);
                  }}
                />
              </Popconfirm>
            </Tooltip>
          </div>
        );
      },
    },
    {
      title: t.actions,
      width: "26%",
      render: (_: unknown, mount: Mount) => (
        <Space>
          <Tooltip title={t.edit}>
            <Button
              aria-label={t.edit}
              icon={<Pencil size={16} />}
              onClick={() => void edit(mount)}
            />
          </Tooltip>
          <Popconfirm
            title={t.removeConfirm}
            onConfirm={() => void remove(mount.id)}
          >
            <Tooltip title={t.remove}>
              <Button aria-label={t.remove} icon={<Trash2 size={16} />} />
            </Tooltip>
          </Popconfirm>
        </Space>
      ),
    },
  ];
  const empty = (
    <Empty
      image={Empty.PRESENTED_IMAGE_SIMPLE}
      description={
        <>
          <b>{t.empty}</b>
          <div>{t.emptyText}</div>
          <Button
            type="primary"
            icon={<Plus size={15} />}
            onClick={() => void add()}
          >
            {t.add}
          </Button>
        </>
      }
    />
  );

  return (
    <>
      <Table
        rowKey="id"
        columns={columns}
        dataSource={mounts}
        pagination={false}
        tableLayout="fixed"
        expandable={{
          expandedRowKeys: errorRows.map((mount) => mount.id),
          showExpandColumn: false,
          expandedRowRender: (mount: Mount) => {
            const stale = states[mount.id]?.Err === "staleMount";
            return (
              <Alert
                className="mount-row-alert"
                type={states[mount.id]?.Err === "serverNotAnswering" ? "warning" : "error"}
                showIcon={false}
                message={errorFor(mount)}
                action={stale ? <Button size="small" loading={busy === mount.id} onClick={() => void cleanStale(mount.id)}>{t.cleanUp}</Button> : undefined}
              />
            );
          },
        }}
        locale={{ emptyText: empty }}
      />
      {!availability[0] ? <div className="footnote">{t[availability[1]] ?? availability[1]}</div> : null}
    </>
  );
}
