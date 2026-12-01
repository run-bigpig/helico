import type { NativeDropFile } from './desktop-bridge'

// Only the desktop bridge registers the results of native drops and file dialogs. A browser
// File's name and metadata cannot identify a particular path on the local machine.
const paths = new WeakMap<File | NativeDropFile, Pick<NativeDropFile, 'path' | 'localPath'>>()

export function registerNativeFiles(files: readonly NativeDropFile[]): void {
  for (const file of files) paths.set(file, { path: file.path, localPath: file.localPath })
}

export function registerNativeImage(file: File, source: NativeDropFile): void {
  const known = paths.get(source)
  if (known) paths.set(file, known)
}

export function nativePathForFile(file: File | NativeDropFile): string {
  return paths.get(file)?.path ?? ''
}

export function nativeLocalPathForFile(file: File | NativeDropFile): string {
  return paths.get(file)?.localPath ?? ''
}
