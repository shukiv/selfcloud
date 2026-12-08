import { describe, expect, it } from "vitest";
import { dictionaries } from "./i18n";
import { elideMountLocation, emptyMountCopy, initialMountForm, localeDirection, mountErrorField, mountLocationField, validationPeers } from "./viewModels";

describe("desktop view models", () => {
  it("selects the Windows letter control and Linux path control", () => {
    expect(mountLocationField("windows")).toBe("letter");
    expect(mountLocationField("linux")).toBe("path");
    expect(mountLocationField("darwin")).toBe("path");
  });

  it("sets Arabic and Hebrew to right-to-left", () => {
    expect(localeDirection("ar")).toBe("rtl");
    expect(localeDirection("he")).toBe("rtl");
    expect(localeDirection("en")).toBe("ltr");
  });

  it("keeps the mount path's last segment visible when eliding", () => {
    expect(elideMountLocation("/home/user/Research", 12)).toBe("…/Research");
    expect(elideMountLocation("/home/user/Research", 5)).toBe("…/Research");
  });

  it("maps validation errors to the field that should show them", () => {
    expect(mountErrorField("invalid path" )).toBe("path");
    expect(mountErrorField("drive letter is already assigned")).toBe("letter");
    expect(mountErrorField("folder id is invalid")).toBe("folder_id");
    expect(mountErrorField("cache size is invalid")).toBe("cache_gib");
    expect(mountErrorField("name is required")).toBe("name");
    expect(mountErrorField("unexpected server error")).toBeUndefined();
  });

  it("shows an empty-table title, description and add action", () => {
    expect(emptyMountCopy(dictionaries.en)).toEqual({
      title: "No mounts yet",
      description: "Choose what to sync and where it should appear.",
      action: "Add a mount",
    });
  });

  it("defaults to the preferred free letter and safe cache settings", () => {
    expect(initialMountForm("/home/user/Selfcloud", ["S:", "R:"])).toMatchObject({
      what: "drive", name: "Selfcloud", auto_mount: true, cache_gib: 10, letter: "R:", path: "/home/user/Selfcloud",
    });
    expect(initialMountForm("/home/user/Selfcloud", [])).toMatchObject({ letter: undefined });
  });

  it("excludes the edited mount from duplicate letter and path validation", () => {
    const mounts = [
      { id: "first", what: "drive", name: "First", auto_mount: true, cache_gib: 10 },
      { id: "second", what: "drive", name: "Second", auto_mount: true, cache_gib: 10 },
    ];
    expect(validationPeers(mounts, "first").map(mount => mount.id)).toEqual(["second"]);
    expect(validationPeers(mounts, undefined)).toEqual(mounts);
  });
});
