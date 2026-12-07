import AccountsIcon from "~icons/ri/user-settings-line";
import SearchIcon from "~icons/ri/search-eye-line";
import TasksIcon from "~icons/ri/task-line";
import SettingsIcon from "~icons/ri/settings-3-line";
import TokenIcon from "~icons/ri/key-2-line";
const Layout = () => import("@/layout/index.vue");
export default [
  {
    path: "/accounts",
    name: "AccountsRoot",
    component: Layout,
    redirect: "/accounts/index",
    meta: { title: "账号管理", icon: AccountsIcon, rank: 1 },
    children: [
      {
        path: "/accounts/index",
        name: "Accounts",
        component: () => import("@/views/accounts/index.vue"),
        meta: { title: "账号管理", keepAlive: true }
      }
    ]
  },
  {
    path: "/search",
    name: "SearchRoot",
    component: Layout,
    redirect: "/search/index",
    meta: { title: "搜索与结果", icon: SearchIcon, rank: 2 },
    children: [
      {
        path: "/search/index",
        name: "FofaSearch",
        component: () => import("@/views/search/index.vue"),
        meta: { title: "搜索与结果", keepAlive: true }
      }
    ]
  },
  {
    path: "/tasks",
    name: "TasksRoot",
    component: Layout,
    redirect: "/tasks/index",
    meta: { title: "任务管理", icon: TasksIcon, rank: 3 },
    children: [
      {
        path: "/tasks/index",
        name: "Tasks",
        component: () => import("@/views/tasks/index.vue"),
        meta: { title: "任务管理", keepAlive: true }
      }
    ]
  },
  {
    path: "/tokens",
    name: "TokensRoot",
    component: Layout,
    redirect: "/tokens/index",
    meta: { title: "API Token", icon: TokenIcon, rank: 4 },
    children: [
      {
        path: "/tokens/index",
        name: "ApiTokens",
        component: () => import("@/views/tokens/index.vue"),
        meta: { title: "API Token", keepAlive: true }
      }
    ]
  },
  {
    path: "/settings",
    name: "SettingsRoot",
    component: Layout,
    redirect: "/settings/index",
    meta: { title: "设置", icon: SettingsIcon, rank: 5 },
    children: [
      {
        path: "/settings/index",
        name: "Settings",
        component: () => import("@/views/settings/index.vue"),
        meta: { title: "设置", keepAlive: true }
      }
    ]
  }
] satisfies RouteConfigsTable[];
