import {
  Button,
  Empty,
  Popconfirm,
  Space,
  Switch,
  Table,
  Tooltip,
} from "antd";
import { useEffect, useRef, useState } from "react";
import { Pencil, Plus, Trash2 } from "lucide-react";
import { MountService, type Mount } from "./bindings";
import { elideMountLocation } from "./viewModels";

type Words = Record<string, string>;
type MountWithStatus = Mount & { mounted?: boolean };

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
        return <MountLocation location={location} />;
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
