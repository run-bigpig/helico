import { z } from 'zod'
import { ModelProviderId, ProviderUrl } from './model-provider'

const fields = {
  enabled: z.boolean(),
  providerId: z.union([ModelProviderId, z.literal('')]),
  baseUrl: z.union([ProviderUrl, z.literal('')]),
  model: z.string().trim().max(200)
}

export const ImageSettings = z.object({
  ...fields,
  hasKey: z.boolean(),
  integrationError: z.string().optional()
})
export type ImageSettings = z.infer<typeof ImageSettings>

export const ImageSettingsInput = z.object({
  ...fields,
  apiKey: z.string().trim().min(1).max(4096).nullable()
})
