// 响应式storage
import { reactive, type App } from "vue";
import { storageLocal } from "@/utils/storage";
import { routerArrays } from "@/layout/types";
import { responsiveStorageNameSpace } from "@/config";

export const injectResponsiveStorage = (app: App, config: PlatformConfigs) => {
  const nameSpace = responsiveStorageNameSpace();
  const storage = storageLocal();
  const savedTags = storage.getItem(`${nameSpace}tags`);
  const configObj: ResponsiveStorage = {
    // layout模式以及主题
    layout: {
      layout: config.Layout ?? "vertical",
      theme: config.Theme ?? "light",
      darkMode: config.DarkMode ?? false,
      sidebarStatus: config.SidebarStatus ?? true,
      epThemeColor: config.EpThemeColor ?? "#409EFF",
      themeColor: config.Theme ?? "light", // 主题色（对应系统配置中的主题色，与theme不同的是它不会受到浅色、深色整体风格切换的影响，只会在手动点击主题色时改变）
      overallStyle: config.OverallStyle ?? "light", // 整体风格（浅色：light、深色：dark、自动：system）
      ...storage.getItem<object>(`${nameSpace}layout`)
    },
    // 系统配置-界面显示
    configure: {
      grey: config.Grey ?? false,
      weak: config.Weak ?? false,
      hideTabs: config.HideTabs ?? false,
      showLogo: config.ShowLogo ?? true,
      showModel: config.ShowModel ?? "smart",
      multiTagsCache: config.MultiTagsCache ?? false,
      stretch: config.Stretch ?? false,
      ...storage.getItem<object>(`${nameSpace}configure`)
    }
  };
  if (configObj.configure.multiTagsCache) {
    configObj.tags = Array.isArray(savedTags) ? savedTags : routerArrays;
  }

  // Preserve the template's reactive preference API without making successful
  // localStorage access a prerequisite for mounting the application.
  for (const key of Object.keys(configObj)) {
    const storageKey = `${nameSpace}${key}`;
    storage.setItem(storageKey, configObj[key]);
    Object.defineProperty(configObj, key, {
      enumerable: true,
      configurable: true,
      get: () => storage.getItem(storageKey),
      set: value => storage.setItem(storageKey, value)
    });
  }
  app.config.globalProperties.$storage = reactive(configObj);
};
