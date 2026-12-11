import {currentLocale, tr} from "./i18n.js";

export function bindTaskAttachmentDrop(
  composer: HTMLElement,
  hint: HTMLElement,
  blockedReason: () => string,
  upload: (files: File[]) => void,
  showError: (message: string) => void,
): void {
  let depth = 0;

  const showHint = (reason: string) => {
    composer.dataset.attachmentDrag = reason ? "blocked" : "ready";
    const text = reason ? tr(reason) : currentLocale() === "en-US" ? "Drop to upload attachments" : "松开以上传附件";
    if (hint.textContent !== text) hint.textContent = text;
    hint.hidden = false;
  };
  const clearHint = () => {
    depth = 0;
    delete composer.dataset.attachmentDrag;
    hint.hidden = true;
  };
  const containsFiles = (event: DragEvent) => event.dataTransfer?.types.includes("Files");

  composer.addEventListener("dragenter", event => {
    if (!containsFiles(event)) return;
    event.preventDefault();
    depth++;
    showHint(blockedReason());
  });
  composer.addEventListener("dragover", event => {
    if (!event.dataTransfer || !containsFiles(event)) return;
    event.preventDefault();
    const reason = blockedReason();
    event.dataTransfer.dropEffect = reason ? "none" : "copy";
    showHint(reason);
  });
  composer.addEventListener("dragleave", event => {
    if (depth === 0 && hint.hidden) return;
    depth = Math.max(0, depth - 1);
    if (event.relatedTarget && event.relatedTarget instanceof Node && composer.contains(event.relatedTarget)) return;
    if (event.relatedTarget || depth === 0) clearHint();
  });
  composer.addEventListener("drop", event => {
    if (!event.dataTransfer || !containsFiles(event)) return;
    event.preventDefault();
    clearHint();
    const reason = blockedReason();
    if (reason) {
      showError(reason);
      return;
    }
    const {files, items} = event.dataTransfer;
    const droppedFiles = Array.from(files);
    const invalidItem = Array.from(items).some(item =>
      item.kind === "file" && (item.webkitGetAsEntry?.()?.isDirectory || !item.getAsFile()),
    );
    if (invalidItem || !droppedFiles.length || droppedFiles.some(file => !file.name || file.size === 0)) {
      showError(currentLocale() === "en-US" ? "Choose readable, non-empty files. Folders are unsupported." : "请选择可读取的非空文件，附件不支持文件夹");
      return;
    }
    upload(droppedFiles);
  });
}
