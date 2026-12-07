import { defineStore } from "pinia";
import { store } from "../utils";
import { api } from "@/api/panel";
import { getSession } from "@/utils/session";
export const useUserStore = defineStore("pure-user", {
  state: () => ({
    avatar: "",
    username: getSession().user?.username || "",
    loggingOut: false,
    nickname: "",
    roles: [] as string[],
    permissions: [] as string[],
    isRemembered: true,
    loginDay: 7
  }),
  actions: {
    SET_AVATAR(value: string) {
      this.avatar = value;
    },
    SET_USERNAME(value: string) {
      this.username = value;
    },
    SET_NICKNAME(value: string) {
      this.nickname = value;
    },
    SET_ROLES(value: string[]) {
      this.roles = value;
    },
    SET_PERMS(value: string[]) {
      this.permissions = value;
    },
    SET_ISREMEMBERED(value: boolean) {
      this.isRemembered = value;
    },
    SET_LOGINDAY(value: number) {
      this.loginDay = value;
    },
    async logOut() {
      if (this.loggingOut) return;
      this.loggingOut = true;
      try {
        await api.logout();
        this.username = "";
      } finally {
        this.loggingOut = false;
      }
    }
  }
});
export const useUserStoreHook = () => useUserStore(store);
