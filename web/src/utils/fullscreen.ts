import { useFullscreen, type MaybeElementRef } from "@vueuse/core";
import { notifyWarning } from "@/utils/panel";

export function usePanelFullscreen(target?: MaybeElementRef) {
  const fullscreen = useFullscreen(target);
  async function toggle() {
    if (!fullscreen.isSupported.value) {
      notifyWarning("当前浏览器不支持全屏");
      return;
    }
    try {
      await fullscreen.toggle();
    } catch {
      notifyWarning("当前环境不允许切换全屏");
    }
  }
  return {
    isFullscreen: fullscreen.isFullscreen,
    isSupported: fullscreen.isSupported,
    toggle
  };
}
