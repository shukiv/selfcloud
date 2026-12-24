import * as auth from "../bindings/github.com/shukiv/selfcloud/desktop/internal/app/authservice.js";
import * as mounts from "../bindings/github.com/shukiv/selfcloud/desktop/internal/app/mountservice.js";
import * as settings from "../bindings/github.com/shukiv/selfcloud/desktop/internal/app/settingsservice.js";
import * as update from "../bindings/github.com/shukiv/selfcloud/desktop/internal/app/updateservice.js";
import type { Mount as MountModel } from "../bindings/github.com/shukiv/selfcloud/desktop/internal/config/models.js";
import type { FolderEntry } from "../bindings/github.com/shukiv/selfcloud/internal/cli/files/models.js";
import type { Status as StatusModel } from "../bindings/github.com/shukiv/selfcloud/desktop/internal/app/models.js";

export type Mount = MountModel;
export type Status = StatusModel;
export type { UpdateNotice } from "../bindings/github.com/shukiv/selfcloud/desktop/internal/app/models.js";
export type Space = FolderEntry;
export type { State as MountState, PendingFile } from "../bindings/github.com/shukiv/selfcloud/desktop/internal/engine/models.js";
export const AuthService = () => auth;
export const MountService = () => mounts;
export const SettingsService = () => settings;
export const UpdateService = () => update;
