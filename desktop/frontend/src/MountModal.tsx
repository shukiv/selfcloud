import { useEffect, useState } from "react";
import type { ChangeEventHandler } from "react";
import {
  Button,
  Form,
  Input,
  InputNumber,
  Modal,
  Select,
  Switch,
  Tooltip,
  message,
} from "antd";
import { FolderOpen } from "lucide-react";
import { MountService, type Mount, type Space } from "./bindings";
import { mountLocationField, validationPeers } from "./viewModels";
import { validateLetter, validateMountPath } from "./validation";
import { errorText } from "./errorText";

type Words = Record<string, string>;
type MountField = "path" | "letter" | "folder_id" | "cache_gib" | "name";

export function handleMountSaveError(
  error: unknown,
  t: Words,
  platform: string,
  what: "drive" | "folder",
  setFieldError: (field: MountField, text: string) => void,
  showError: (text: string) => void,
): void {
  const text = errorText(error, t["error.unknown"]);
  const cause = typeof error === "object" && error !== null && "cause" in error
    ? error.cause
    : undefined;
  const candidate = typeof cause === "object" && cause !== null && "field" in cause
    ? cause.field
    : undefined;
  const field = candidate === "path" || candidate === "letter" || candidate === "folder_id" || candidate === "cache_gib" || candidate === "name"
    ? candidate
    : null;
  const validationKey = field === "path"
    ? "validation.pathError"
    : field === "letter"
      ? "validation.letterError"
      : field === "folder_id"
        ? "validation.folderError"
        : field === "cache_gib"
          ? "validation.cacheError"
          : field === "name"
            ? "validation.nameError"
            : null;

  const rendered = field === "path" || field === "letter"
    ? field === mountLocationField(platform)
    : field === "folder_id"
      ? what === "folder"
      : true;
  if (field && validationKey && rendered) setFieldError(field, t[validationKey]);
  else if (field && validationKey) showError(t[validationKey]);
  else showError(text);
}

interface Props {
  t: Words;
  open: boolean;
  mount: Mount | null;
  mounts: Mount[];
  platform: string;
  home: string;
  close: () => void;
  saved: () => Promise<void>;
  msg: ReturnType<typeof message.useMessage>[0];
}

export function MountPathInput({
  browse,
  onBrowse,
  value,
  onChange,
}: {
  browse: string;
  onBrowse: () => void;
  value?: string;
  onChange?: ChangeEventHandler<HTMLInputElement>;
}) {
  return (
    <Input
      dir="ltr"
      classNames={{ input: "desktop-ltr-input" }}
      style={{ direction: "ltr", textAlign: "left" }}
      value={value}
      onChange={onChange}
      suffix={
        <Tooltip title={browse}>
          <Button type="text" aria-label={browse} icon={<FolderOpen size={16} />} onClick={onBrowse} />
        </Tooltip>
      }
    />
  );
}

export default function MountModal({
  t,
  open,
  mount,
  mounts,
  platform,
  home,
  close,
  saved,
  msg,
}: Props) {
  const [form] = Form.useForm<Mount>();
  const [spaces, setSpaces] = useState<Space[]>([]);
  const [letters, setLetters] = useState<string[]>([]);
  const [spacesError, setSpacesError] = useState("");
  const [saving, setSaving] = useState(false);
  const [homeValue, setHomeValue] = useState(home);

  useEffect(() => {
    if (!open) return;
    let active = true;

    const load = async () => {
      try {
        const [availableSpaces, availableLetters, defaultPath] = await Promise.all([
          MountService().Spaces(),
          MountService().FreeLetters(),
          MountService().DefaultMountPath(),
        ]);
        if (!active) return;

        const currentLetters = availableLetters ?? [];
        setSpaces(availableSpaces ?? []);
        setLetters(
          mount?.letter && !currentLetters.includes(mount.letter)
            ? [mount.letter, ...currentLetters]
            : currentLetters,
        );
        setSpacesError("");
        setHomeValue(defaultPath.replace(/[\\/]Selfcloud$/, ""));
        form.setFieldsValue(
          mount ?? {
            what: "drive",
            name: "Selfcloud",
            auto_mount: true,
            cache_gib: 10,
            letter: currentLetters.includes("R:") ? "R:" : currentLetters[0],
            path: defaultPath,
          },
        );
      } catch (error) {
        setSpacesError(errorText(error, t["error.unknown"]));
      }
    };

    void load();
    return () => {
      active = false;
    };
  }, [open, mount, form]);

  const save = async () => {
    setSaving(true);
    try {
      const values = await form.validateFields();
      const mountData: Mount =
        values.what === "drive"
          ? {
              id: mount?.id ?? "",
              what: "drive",
              name: values.name,
              letter: values.letter,
              path: values.path,
              auto_mount: values.auto_mount,
              cache_gib: values.cache_gib,
            }
          : {
              id: mount?.id ?? "",
              what: "folder",
              folder_id: values.folder_id,
              name: values.name,
              letter: values.letter,
              path: values.path,
              auto_mount: values.auto_mount,
              cache_gib: values.cache_gib,
            };

      if (mount) {
        await MountService().Update(mountData);
      } else {
        await MountService().Add(mountData);
      }
      close();
      await saved();
    } catch (error) {
      handleMountSaveError(error, t, platform, form.getFieldValue("what"), (field, text) => form.setFields([{ name: field, errors: [text] }]), msg.error);
    } finally {
      setSaving(false);
    }
  };

  const location = mountLocationField(platform);
  const peers = validationPeers(mounts, mount?.id).map((item) =>
    location === "letter" ? item.letter ?? "" : item.path ?? "",
  );
  const validateTarget = (_: unknown, value: unknown) => {
    const error = validateLetter(String(value ?? ""), peers);
    return error ? Promise.reject(new Error(t[error] ?? error)) : Promise.resolve();
  };
  const validatePath = (_: unknown, value: unknown) => {
    const error = validateMountPath(String(value ?? ""), homeValue, peers);
    return error ? Promise.reject(new Error(t[error] ?? error)) : Promise.resolve();
  };
  const pickFolder = async () => {
    try {
      const path = await MountService().PickFolder(t.chooseMountFolder);
      if (path) form.setFieldValue("path", path);
    } catch (error) {
      msg.error(errorText(error, t["error.unknown"]));
    }
  };

  return (
    <Modal
      title={mount ? t.editMount : t.add}
      open={open}
      onCancel={close}
      onOk={() => void save()}
      confirmLoading={saving}
      okText={t.save}
      cancelText={t.cancel}
    >
      {spacesError ? (
        <p role="alert">
          {t.spacesError}: {spacesError}
        </p>
      ) : null}
      <Form
        form={form}
        layout="vertical"
        initialValues={{ what: "drive", auto_mount: true, cache_gib: 10 }}
      >
        <Form.Item name="what" label={t.what}>
          <Select
            options={[
              { value: "drive", label: t.drive },
              { value: "folder", label: t.folder },
            ]}
            onChange={(value) => {
              if (value === "drive") form.setFieldValue("folder_id", undefined);
            }}
          />
        </Form.Item>
        <Form.Item noStyle shouldUpdate>
          {({ getFieldValue }) =>
            getFieldValue("what") === "folder" ? (
              <Form.Item
                name="folder_id"
                label={t.space}
                rules={[{ required: true, message: t.required }]}
              >
                <Select
                  options={spaces.map((space) => ({
                    value: space.ID,
                    label: space.Name,
                  }))}
                />
              </Form.Item>
            ) : null
          }
        </Form.Item>
        <Form.Item
          name="name"
          label={t.name}
          rules={[{ required: true, message: t.required }]}
        >
          <Input />
        </Form.Item>
        {location === "letter" ? (
          <Form.Item
            name="letter"
            label={t.letter}
            rules={[
              { required: true, message: t.required },
              { validator: validateTarget },
            ]}
          >
            <Select
              style={{ direction: "ltr", textAlign: "left" }}
              options={letters.map((value) => ({ value, label: value }))}
            />
          </Form.Item>
        ) : (
          <Form.Item
            name="path"
            label={t.path}
            rules={[
              { required: true, message: t.required },
              { validator: validatePath },
            ]}
          >
            <MountPathInput browse={t.browse} onBrowse={() => void pickFolder()} />
          </Form.Item>
        )}
        <Form.Item name="auto_mount" label={t.auto} valuePropName="checked">
          <Switch />
        </Form.Item>
        <Form.Item name="cache_gib" label={t.cache}>
          <InputNumber min={1} max={1024} />
        </Form.Item>
        <Form.Item>
          <div className="readonly-note">{t.readonly}</div>
        </Form.Item>
      </Form>
    </Modal>
  );
}
