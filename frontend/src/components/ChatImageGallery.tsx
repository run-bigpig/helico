import { createContext } from 'react'
import type { ViewerImage } from './ImageViewer'

export const ChatImageGallery = createContext<{ conversationId: string; images: readonly ViewerImage[] } | null>(null)
