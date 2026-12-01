import { z } from 'zod'
import { BUILTIN_PET_ID, PetId } from '@helico/protocol'

export type PetStyle = string
const retiredPets = new Set(['clay', 'moss', 'zip', 'helico-dusk'])
export const isRetiredPet = (id: string): boolean => retiredPets.has(id)
export const PetStylePreference = PetId.refine((id) => !isRetiredPet(id)).catch(BUILTIN_PET_ID)
export const PetLevelPreference = z.enum(['off', 'quiet', 'medium', 'lively']).catch('medium')
export const PetSizePreference = z.number().int().min(60).max(192).catch(80)
