import { getSession } from "./session";
// Compatibility types used by the upstream layout. API credentials never enter it.
export interface DataInfo<T> {
  accessToken: string;
  expires: T;
  refreshToken?: string;
  avatar?: string;
  username?: string;
  nickname?: string;
  roles?: string[];
  permissions?: string[];
}
export const userKey = "fofa-panel-user";
export const hasPerms = (_value: string | string[]) =>
  getSession().authenticated;
