// FOFA pages use api/panel.ts. No automatic token refresh or request replay.
import axios, { type AxiosRequestConfig } from "axios";
const request = async <T>(
  method: string,
  url: string,
  config: AxiosRequestConfig = {}
) => {
  if (new URL(url, location.origin).origin !== location.origin)
    throw new Error("面板只支持同源请求");
  const response = await axios.request<T>({
    method,
    url,
    ...config,
    withCredentials: true
  });
  return response.data;
};
export const http = {
  request,
  get: <T, P = unknown>(url: string, config?: AxiosRequestConfig<P>) =>
    request<T>("GET", url, config),
  post: <T, P = unknown>(url: string, config?: AxiosRequestConfig<P>) =>
    request<T>("POST", url, config)
};
