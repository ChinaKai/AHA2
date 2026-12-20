import {bindAppResources, local, renderAppResources} from "./app_resources.js";
export {leaveAppResources} from "./app_resources.js";
import {icon} from "./icons.js";
import {bindHardwareResources, renderHardwareResources} from "./hardware_resources.js";
import {bindMailResources, renderMailResources} from "./mail_resources.js";
import {bindBrowserResources, renderBrowserResources} from "./browser_resources.js";
import type {MailResourcesData, MailResourceActions} from "./mail_resources.js";
import type {BrowserResourcesData, BrowserResourceActions} from "./browser_resources.js";
import type {HardwareResource} from "./types.js";

export type ResourcesTab = "hardware" | "mail" | "browser" | "apps";

type Notice = (type: "error" | "notice", message: string) => void;

export interface ResourcesPageData {
  tab: ResourcesTab;
  hardware: HardwareResource[];
  mail: MailResourcesData;
  browser: BrowserResourcesData;
}

export interface ResourcesPageActions {
  reloadHardware: () => Promise<void>;
  mail: MailResourceActions;
  browser: BrowserResourceActions;
  notify: Notice;
}

function tabButton(active: ResourcesTab, id: ResourcesTab, label: string, iconName: string): string {
  return `<button type="button" class="resource-tab ${active === id ? "active" : ""}" data-resources-tab="${id}" role="tab" aria-selected="${active === id}">${icon(iconName)}${label}</button>`;
}

export function renderResourcesPage(data: ResourcesPageData): string {
  const panel = data.tab === "apps" ? renderAppResources()
    : data.tab === "mail" ? renderMailResources(data.mail)
    : data.tab === "browser" ? renderBrowserResources(data.browser)
    : renderHardwareResources(data.hardware);
  // Every view except Resources already owns a .page container. Without it the
  // content sits flush against the screen edge on phones and the toolbar has
  // no horizontal padding, so keep the same shell here instead of styling the
  // section itself.
  return `<section class="page resources-page"><section class="resources-view">
    <header class="page-head"><div><h1>${local("资源","Resources")}</h1><p>${local("管理硬件、邮件、浏览器和独立应用。所有者可在 Task 的共享控制中共享应用。","Manage hardware, mail, browsers and standalone apps. Owners can share apps from a Task’s Shared control panel.")}</p></div>
    <div class="resource-tabs" role="tablist" aria-label="${local("资源类型","Resource type")}">${tabButton(data.tab, "hardware", local("硬件","Hardware"), "hardware")}${tabButton(data.tab, "mail", local("邮件","Mail"), "mail")}${tabButton(data.tab, "browser", local("浏览器","Browsers"), "browser")}${tabButton(data.tab, "apps", local("应用","Apps"), "monitor")}</div></header>
    <div class="resources-panel" role="tabpanel">${panel}</div>
  </section></section>`;
}

export function bindResourcesPage(data: ResourcesPageData, actions: ResourcesPageActions): void {
  bindHardwareResources(data.hardware, actions.reloadHardware, actions.notify);
  if (data.tab === "apps") bindAppResources();
  if (data.tab === "mail") bindMailResources(data.mail, actions.mail);
  if (data.tab === "browser") bindBrowserResources(data.browser, actions.browser);
  document.querySelectorAll<HTMLElement>("[data-resources-tab]").forEach(button => button.addEventListener("click", () => {
    const tab = (button.dataset.resourcesTab === "apps" ? "apps" : button.dataset.resourcesTab === "mail" ? "mail"
      : button.dataset.resourcesTab === "browser" ? "browser" : "hardware") as ResourcesTab;
    window.dispatchEvent(new CustomEvent("aha-resources-tab", {detail: tab}));
  }));
}
