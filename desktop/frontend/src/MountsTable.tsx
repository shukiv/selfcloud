import {
  Button,
  Empty,
  Popconfirm,
  Space,
  Switch,
  Table,
  Tooltip,
} from "antd";
import { Pencil, Plus, Trash2 } from "lucide-react";
import { MountService, type Mount } from "./bindings";

type Words = Record<string, string>;
type MountWithStatus = Mount & { mounted?: boolean };
interface Props {
  t: Words;
  mounts: Mount[];
  refresh: () => Promise<void>;
  add: () => Promise<void>;
  edit: (mount: Mount) => Promise<void>;
  msg: { error: (text: string) => void };
}

export default function MountsTable({
  t,
  mounts,
  refresh,
  add,
  edit,
  msg,
}: Props) {
  const remove = async (id: string) => {
    try {
      await MountService().Remove(id);
      await refresh();
    } catch (error) {
      msg.error(error instanceof Error ? error.message : String(error));
    }
  };

  const columns = [
    {
      title: t.what,
      dataIndex: "what",
      width: "25%",
      minWidth: 112,
      render: (value: string) => (
        <span className="mount-what">{value === "drive" ? t.drive : t.folder}</span>
      ),
    },
    {
      title: t.where,
      width: "27%",
      render: (_: unknown, mount: Mount) => {
        const location = mount.letter || mount.path || mount.name;
        const separator = location.includes("\\") ? "\\" : "/";
        const parts = location.split(/[\\/]/);
        const visible = parts.length > 2
          ? `${parts[0]}${separator}…${separator}${parts.at(-1)}`
          : location;
        return <span className="mount-location" dir="ltr" title={location}>{visible}</span>;
      },
    },
    {
      title: t.status,
      width: "29%",
      render: (_: unknown, mount: Mount) => {
        const mounted = (mount as MountWithStatus).mounted ?? false;
        return (
          <div className="mount-status">
            <Switch checked={mounted} disabled />
            <span>{mounted ? t.mounted : t.notMounted}</span>
          </div>
        );
      },
    },
    {
      title: t.actions,
      width: "24%",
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
        locale={{ emptyText: empty }}
      />
      <div className="footnote">{t.mounting}</div>
    </>
  );
}
