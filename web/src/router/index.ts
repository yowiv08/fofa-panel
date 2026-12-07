import {
  createRouter,
  createWebHashHistory,
  type RouteRecordRaw,
  type RouteComponent
} from "vue-router";
import { getConfig } from "@/config";
import NProgress from "@/utils/progress";
import remainingRouter from "./modules/remaining";
import home from "./modules/home";
import panel from "./modules/panel";
import { usePermissionStoreHook } from "@/store/modules/permission";
import { useMultiTagsStoreHook } from "@/store/modules/multiTags";
import { ensureSession } from "@/api/panel";
import { handleAliveRoute } from "./utils";
export const constantMenus = [
  home,
  ...panel,
  ...remainingRouter
] as unknown as RouteComponent[];
export const constantRoutes = [home, ...panel] as RouteRecordRaw[];
export const remainingPaths = remainingRouter.map(route => route.path);
export const router = createRouter({
  history: createWebHashHistory(),
  routes: [
    ...constantRoutes,
    ...remainingRouter,
    {
      path: "/:pathMatch(.*)*",
      name: "PageNotFound",
      component: () => import("@/views/error/404.vue"),
      meta: { title: "页面不存在", showLink: false }
    }
  ] as RouteRecordRaw[],
  scrollBehavior: (_to, _from, saved) => saved || { top: 0 }
});
const loadedPaths = new Set<string>();
export const resetLoadedPaths = () => loadedPaths.clear();
export function resetRouter() {
  resetLoadedPaths();
  usePermissionStoreHook().clearAllCachePage();
}
router.beforeEach(async to => {
  to.meta.loaded = loadedPaths.has(to.path);
  if (!to.meta.loaded) NProgress.start();
  document.title = `${to.meta.title || "控制台"} · ${getConfig().Title || "FOFA 面板"}`;
  if (to.path === "/login") return true;
  const session = await ensureSession().catch(() => null);
  if (!session?.authenticated)
    return { path: "/login", query: { redirect: to.fullPath } };
  if (!usePermissionStoreHook().wholeMenus.length)
    usePermissionStoreHook().handleWholeMenus([]);
  if (to.meta.keepAlive) handleAliveRoute(to as ToRouteType, "add");
  if (to.meta.showLink !== false && to.meta.title) {
    useMultiTagsStoreHook().handleTags("push", {
      path: to.path,
      name: to.name as string,
      meta: to.meta
    });
  }
  return true;
});
router.afterEach(to => {
  loadedPaths.add(to.path);
  NProgress.done();
});
router.onError(() => NProgress.done());
export default router;
