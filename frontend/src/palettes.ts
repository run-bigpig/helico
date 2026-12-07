import { localized, t } from './i18n'
// The palettes the interface comes in. Each is a block of tokens in styles.css under
// [data-palette]; this is the list the settings offer and the preference is checked against.
export const PALETTES = ['terracotta', 'indigo', 'nord', 'paper', 'catppuccin', 'forest', 'jade', 'rose', 'amber', 'graphite'] as const
export type Palette = (typeof PALETTES)[number]

// Each palette's name, and where its colours come from, for the settings.
export const PALETTE_LABEL: Record<Palette, { name: string; origin: string }> = localized(() => ({
  terracotta: { name: t('palettes.terracotta'), origin: t('palettes.helicoDefaultNeutralGraysWithTerracotta') },
  indigo: { name: t('palettes.indigo'), origin: t('palettes.fromLinearCoolGraysWithIndigo') },
  nord: { name: t('palettes.nord'), origin: t('palettes.fromNordPolarBlueGraysAndFrost') },
  paper: { name: t('palettes.paper'), origin: t('palettes.warmPaperInspiredByNotionAndReadersWith') },
  catppuccin: { name: t('palettes.catppuccin'), origin: t('palettes.fromCatppuccinLatteAndMochaWithLavender') },
  forest: { name: t('palettes.forest'), origin: t('palettes.forestDescription') },
  jade: { name: t('palettes.jade'), origin: t('palettes.jadeDescription') },
  rose: { name: t('palettes.rose'), origin: t('palettes.roseDescription') },
  amber: { name: t('palettes.amber'), origin: t('palettes.amberDescription') },
  graphite: { name: t('palettes.graphite'), origin: t('palettes.graphiteDescription') }
}))
