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
      render: (value: string) => (value === "drive" ? t.drive : t.folder),
    },
    {
      title: t.where,
      render: (_: unknown, mount: Mount) => mount.letter || mount.path || mount.name,
    },
    {
      title: t.status,
      render: () => (
        <Space>
          <Switch checked={false} disabled />
          <span>{t.mounting}</span>
        </Space>
      ),
    },
    {
      title: t.actions,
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
        locale={{ emptyText: empty }}
      />
      <div className="footnote">{t.mounting}</div>
    </>
  );
}
