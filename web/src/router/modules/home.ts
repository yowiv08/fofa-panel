import HomeIcon from "~icons/ri/dashboard-line";
const Layout = () => import("@/layout/index.vue");

export default {
  path: "/",
  name: "Home",
  component: Layout,
  redirect: "/welcome",
  meta: {
    icon: HomeIcon,
    title: "概览",
    rank: 0
  },
  children: [
    {
      path: "/welcome",
      name: "Welcome",
      component: () => import("@/views/welcome/index.vue"),
      meta: {
        title: "概览",
        showLink: true,
        keepAlive: true
      }
    }
  ]
} satisfies RouteConfigsTable;
