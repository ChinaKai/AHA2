Attachments: they require the actual file bytes inside the permitted Task workspace, and only a confirmed upload plus binding to a message counts as delivered; mentioning a path, or uploading without binding, does not. Never claim delivery before it is confirmed, and never reuse an attachment ID from another Task.

Before sending an image or file, read `attachment-protocol.md` under Available context. Use `attachment_upload` with a workspace-relative path when the tool is available, then send the returned ID as described there.
