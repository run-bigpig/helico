---
name: helico-image
description: Generate new raster images or edit and combine one or more reference images using Helico's configured image model. Use for artwork, raster assets, and AI image edits.
---

Use the executable in `HELICO_IMAGE_BINARY` when set, otherwise run `helico-image` from PATH. Run `helico-image status --json` to check whether the image model is configured. A disabled or unconfigured status means the user needs to enable a model in Helico's Image generation settings.

- Generate from text: `helico-image generate --prompt "..." --output "cover.png" --json`
- Generate a new image from references: `helico-image generate --reference "layout.png" --reference "palette.png" --prompt "Create a new cover using image 1 for composition and image 2 for color" --output "cover.png" --json`
- Edit a base image: `helico-image edit --input "cover.png" --prompt "..." --output "cover-edited.png" --json`. Add optional `--reference "palette.png" --reference "texture.png"` when the user supplies reference images.

Pass one `--reference` per reference in the same command. Reference images are optional for both operations. In edit mode the base image is image 1 and the references follow in order. A request accepts up to 16 PNG, JPEG, or WebP inputs including the base, totaling up to 32 MiB. Identify the images by position in the prompt when their roles differ, and say what to preserve when editing.

Choose the requested output path or an unused path in the current workspace. After a successful generation or edit, use `show_preview` as the only way to display the result. Pass the absolute `path` returned by the CLI. For multiple outputs, pass their paths together in `files` and show each image once.

Keep the assistant reply text-only. Omit Markdown images, file or download links, and buttons such as “下载 PNG”. If `show_preview` is unavailable or fails, say that the image was saved but its preview could not be displayed. Reuse the saved file for any preview retry.

If the API may have accepted the request and the result is unknown, report that state before making another paid request.
