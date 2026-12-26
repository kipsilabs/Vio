import { useId, useState } from "react";
import { captureProfileRequestContext, StaleApiRequestContextError } from "@/api/client";
import { adminAuthorityScope } from "@/api/v2/adminAuthority";
import { SubtitleSettingsLoadError } from "@/components/settings/SubtitleSettingsLoadError";
import { PageHeader } from "@/components/page/PageHeader";
import { SubtitleBrightnessFields } from "@/components/settings/SubtitleBrightnessFields";
import { useSubtitleBrightnessSetting } from "@/hooks/queries/subtitleBrightness";
import {
  type SubtitleBrightness,
  type SubtitleDynamicRange,
  subtitleBrightnessFilter,
} from "@/lib/subtitleBrightness";
import { SettingsGroup } from "@/components/settings/SettingsGroup";
import { LanguageSelect } from "@/components/settings/LanguageSelect";
import { MetadataLanguageSetting } from "@/components/settings/MetadataLanguageSetting";
import { Button } from "@/components/ui/button";
import { SelectItem } from "@/components/ui/select";
import {
  SettingRow,
  SubtitleBehaviorFields,
  SubtitlePreview,
  SubtitleTextFields,
  SubtitleBackgroundFields,
} from "@/components/settings/SubtitleFields";
import { useSubtitleAppearanceSetting } from "@/hooks/queries/subtitleAppearance";
import { SUBTITLE_SYNC_MAX_MS, useSubtitleSyncSetting } from "@/hooks/queries/subtitleSync";
import { useEffectiveSettings } from "@/hooks/queries/settingValues";
import { useProfileDefaultWriter } from "@/hooks/queries/profileDefaults";
import { useOptionalAuth } from "@/hooks/useAuth";
import { SETTING_DEFINITIONS, SETTING_KEYS, type SettingKey } from "@/lib/settingsContract";
import { useT } from "@/i18n";
import { settingUnsetLabel } from "@/lib/settingsText";
import { languagePickerValue, namedLanguageOptionsFor } from "@/lib/languageOptions";
import {
  normalizeMetadataLanguageOverrides,
  type MetadataLanguageOverrides,
} from "@/lib/metadataLanguagePreferences";
import type { SubtitleAppearance } from "@/lib/subtitleAppearance";
import { toast } from "sonner";

import { ResetButton } from "./ResetButton";
import { isImeComposing } from "@/lib/imeComposition";

/* Languages, subtitle behavior and subtitle appearance are profile preferences. */

/** Read in one batch: the language and subtitle rows want every key at once. */
const PROFILE_KEYS: SettingKey[] = [
  SETTING_KEYS.PLAYBACK_AUDIO_LANGUAGE,
  SETTING_KEYS.CATALOG_METADATA_LANGUAGE,
  SETTING_KEYS.CATALOG_METADATA_LANGUAGE_OVERRIDES,
  SETTING_KEYS.PLAYBACK_SUBTITLE_LANGUAGE,
  SETTING_KEYS.PLAYBACK_SUBTITLE_MODE,
  SETTING_KEYS.PLAYBACK_SHOW_FORCED_SUBTITLES,
];

export default function SubtitleAppearanceSettings() {
  const t = useT();
  const {
    appearance: effectiveSettings,
    isCustomized,
    save: saveAppearance,
    reset: resetAppearance,
    isSaving,
  } = useSubtitleAppearanceSetting();
  const subtitleSync = useSubtitleSyncSetting();
  const { data: profileValues } = useEffectiveSettings({ keys: PROFILE_KEYS });
  const {
    save: saveProfileDefault,
    reset: resetProfileDefault,
    isSaving: profilePending,
  } = useProfileDefaultWriter(profileValues);

  // The effective endpoint resolves an unset key to the contract default, so a
  // control can read its value straight off the answer without a local literal.
  const read = <T,>(key: SettingKey) =>
    (profileValues?.[key]?.value ?? SETTING_DEFINITIONS[key].defaultValue) as T;
  // A stored x-silo-original shows as the "Original language" row it equals.
  const audioLanguage = languagePickerValue(
    SETTING_KEYS.PLAYBACK_AUDIO_LANGUAGE,
    read<string | null>(SETTING_KEYS.PLAYBACK_AUDIO_LANGUAGE),
  );
  const metadataLanguage = read<string | null>(SETTING_KEYS.CATALOG_METADATA_LANGUAGE);
  const audioLanguageOptions = namedLanguageOptionsFor(
    SETTING_KEYS.PLAYBACK_AUDIO_LANGUAGE,
    audioLanguage,
    profileValues?.[SETTING_KEYS.PLAYBACK_AUDIO_LANGUAGE]?.suggested_values,
  );
  const metadataLanguageOptions = namedLanguageOptionsFor(
    SETTING_KEYS.CATALOG_METADATA_LANGUAGE,
    metadataLanguage,
    profileValues?.[SETTING_KEYS.CATALOG_METADATA_LANGUAGE]?.suggested_values,
  );
  const subtitleLanguage =
    (profileValues?.[SETTING_KEYS.PLAYBACK_SUBTITLE_LANGUAGE]?.value as
      | string
      | null
      | undefined) ?? "";
  const subtitleMode =
    (profileValues?.[SETTING_KEYS.PLAYBACK_SUBTITLE_MODE]?.value as string | undefined) ?? "auto";
  const originalLanguageLabel = settingUnsetLabel(
    SETTING_DEFINITIONS[SETTING_KEYS.PLAYBACK_AUDIO_LANGUAGE],
  );
  const showForcedSubtitles =
    (profileValues?.[SETTING_KEYS.PLAYBACK_SHOW_FORCED_SUBTITLES]?.value as boolean | undefined) ??
    true;

  const [draftState, setDraftState] = useState<{
    key: string;
    settings: SubtitleAppearance;
  }>({
    key: JSON.stringify(effectiveSettings),
    settings: effectiveSettings,
  });

  const baselineKey = JSON.stringify(effectiveSettings);
  const settings = draftState.key === baselineKey ? draftState.settings : effectiveSettings;

  function update<K extends keyof SubtitleAppearance>(key: K, value: SubtitleAppearance[K]) {
    setDraftState((prev) => ({
      key: baselineKey,
      settings: {
        ...(prev.key === baselineKey ? prev.settings : effectiveSettings),
        [key]: value,
      },
    }));
  }

  function discardLocalChanges() {
    setDraftState({
      key: baselineKey,
      settings: effectiveSettings,
    });
  }

  async function handleSave() {
    try {
      await saveAppearance(settings);
      toast.success(t("web.settings.subtitleAppearance.saved"));
    } catch {
      toast.error(t("web.settings.subtitleAppearance.saveFailed"));
    }
  }

  // Clears the profile's look (and this browser's own copy), so the built-in
  // one applies on every device again. Any unsaved edits go with it.
  async function handleResetAppearance() {
    try {
      await resetAppearance();
      discardLocalChanges();
      toast.success(t("web.settings.subtitleAppearance.resetDone"));
    } catch {
      toast.error(t("web.settings.subtitleAppearance.resetFailed"));
    }
  }

  /**
   * Languages and subtitle behavior write at profile scope: they are the
   * household member's choice, not the screen's. A device override would
   * otherwise keep shadowing the write and snap the control back, so the
   * shared writer clears one when the resolved value came from this device. A
   * library or series override still ranks above the profile row, but those
   * are edited where the content is and stay deliberately untouched here.
   */
  function saveBehavior(key: SettingKey, value: unknown) {
    saveProfileDefault(key, value).catch(() =>
      toast.error(t("web.settings.subtitleAppearance.subtitleSettingSaveFailed")),
    );
  }

  function saveLanguage(key: SettingKey, value: unknown) {
    saveProfileDefault(key, value).catch(() =>
      toast.error(t("web.settings.subtitleAppearance.languageSaveFailed")),
    );
  }

  function saveMetadataOverrides(overrides: MetadataLanguageOverrides) {
    const request =
      Object.keys(overrides).length === 0
        ? resetProfileDefault(SETTING_KEYS.CATALOG_METADATA_LANGUAGE_OVERRIDES)
        : saveProfileDefault(SETTING_KEYS.CATALOG_METADATA_LANGUAGE_OVERRIDES, overrides);
    return request.catch((error) => {
      toast.error(t("web.settings.subtitleAppearance.metadataOverridesSaveFailed"));
      throw error;
    });
  }

  const hasAppearanceChanges = JSON.stringify(settings) !== JSON.stringify(effectiveSettings);
  const hasUnsavedChanges = hasAppearanceChanges || hasBrightnessChanges;

  return (
    <div className="space-y-6">
      <PageHeader
        title={t("web.settings.subtitleAppearance.title")}
        subtitle={t("web.settings.subtitleAppearance.subtitle")}
      />

      <SettingsGroup title={t("web.settings.subtitleAppearance.language.title")}>
        <SettingRow
          label={t("web.settings.subtitleAppearance.language.spokenLabel")}
          description={t("web.settings.subtitleAppearance.language.spokenDescription")}
        >
          {({ id, descriptionId }) => (
            <div className="w-full sm:w-[220px]">
              <LanguageSelect
                id={id}
                aria-describedby={descriptionId}
                value={audioLanguage ?? "none"}
                options={audioLanguageOptions}
                disabled={profilePending}
                placeholder={originalLanguageLabel}
                className="w-full"
                onValueChange={(value) =>
                  // The contract spells "Original language" as null, where
                  // the legacy profile column spelled it as the empty string.
                  saveLanguage(
                    SETTING_KEYS.PLAYBACK_AUDIO_LANGUAGE,
                    value === "none" ? null : value,
                  )
                }
              >
                <SelectItem value="none">{originalLanguageLabel}</SelectItem>
              </LanguageSelect>
            </div>
          )}
        </SettingRow>

        <MetadataLanguageSetting
          fallback={metadataLanguage}
          overrides={normalizeMetadataLanguageOverrides(
            read<unknown>(SETTING_KEYS.CATALOG_METADATA_LANGUAGE_OVERRIDES),
          )}
          languageOptions={metadataLanguageOptions}
          disabled={profilePending}
          onFallbackChange={(language) =>
            saveLanguage(SETTING_KEYS.CATALOG_METADATA_LANGUAGE, language)
          }
          onOverridesChange={saveMetadataOverrides}
        />
      </SettingsGroup>

      <SettingsGroup
        title={t("web.settings.subtitleAppearance.subtitles.title")}
        description={t("web.settings.subtitleAppearance.subtitles.description")}
      >
        <SubtitleBehaviorFields
          subtitleLanguage={subtitleLanguage}
          subtitleMode={subtitleMode}
          showForcedSubtitles={showForcedSubtitles}
          suggestedLanguages={
            profileValues?.[SETTING_KEYS.PLAYBACK_SUBTITLE_LANGUAGE]?.suggested_values
          }
          disabled={profilePending}
          onChange={saveBehavior}
        />
      </SettingsGroup>

      <SettingsGroup
        title={t("web.settings.subtitleAppearance.preview.title")}
        description={t("web.settings.subtitleAppearance.preview.description")}
        actions={
          isCustomized ? (
            <ResetButton
              label={t("web.settings.subtitleAppearance.preview.reset")}
              disabled={isSaving}
              onClick={() => void handleResetAppearance()}
            />
          ) : null
        }
      >
        {loadFailure && <SubtitleSettingsLoadError failure={loadFailure} />}
        <SubtitlePreview
          settings={settings}
          filter={
            brightnessSetting.isSupported
              ? subtitleBrightnessFilter(brightness[previewRange])
              : undefined
          }
        />
        {brightnessSetting.isSupported && (
          <fieldset className="flex flex-wrap gap-2">
            <legend className="mb-2 text-sm font-medium">
              {t("web.settings.subtitleAppearance.brightness.previewRange")}
            </legend>
            {(
              [
                ["sdr", t("web.settings.subtitlePanel.brightnessSdr")],
                ["hdr", t("web.settings.subtitlePanel.brightnessHdr")],
                ["dolbyVision", t("web.settings.subtitlePanel.brightnessDolbyVision")],
              ] as const
            ).map(([range, label]) => (
              <label key={range} className="cursor-pointer">
                <input
                  className="peer sr-only"
                  type="radio"
                  name={previewRangeName}
                  checked={previewRange === range}
                  onChange={() => setPreviewRange(range)}
                />
                <span className="border-border peer-checked:bg-accent peer-checked:text-accent-foreground peer-focus-visible:ring-ring block rounded-full border px-3 py-1 text-sm peer-focus-visible:ring-2">
                  {label}
                </span>
              </label>
            ))}
          </fieldset>
        )}
        <div className="flex flex-wrap gap-2">
          <Button onClick={handleSave} disabled={!hasUnsavedChanges || isSaving}>
            {t("web.settings.subtitleAppearance.preview.save")}
          </Button>
          <Button
            variant="outline"
            onClick={discardLocalChanges}
            disabled={!hasUnsavedChanges || isSaving}
          >
            {t("web.settings.subtitleAppearance.preview.discard")}
          </Button>
        </div>
      </SettingsGroup>

      <SettingsGroup
        title={t("web.settings.subtitleAppearance.text.title")}
        description={t("web.settings.subtitleAppearance.text.description")}
      >
        <SubtitleTextFields settings={settings} update={update} />
      </SettingsGroup>

      <SettingsGroup
        title={t("web.settings.subtitleAppearance.background.title")}
        description={t("web.settings.subtitleAppearance.background.description")}
      >
        <SubtitleBackgroundFields settings={settings} update={update} />
      </SettingsGroup>

      <SettingsGroup
        title={t("web.settings.subtitleAppearance.timing.title")}
        description={t("web.settings.subtitleAppearance.timing.description")}
      >
        <SettingRow
          label={t("web.settings.subtitleAppearance.timing.offset")}
          labelForControl={false}
          description={t("web.settings.subtitleAppearance.timing.offsetDescription")}
        >
          {({ labelId, descriptionId }) => (
            <SubtitleOffsetControl
              labelId={labelId}
              descriptionId={descriptionId}
              valueMs={subtitleSync.offsetMs}
              disabled={!subtitleSync.isLoaded || subtitleSync.isSaving}
              onChange={(ms) =>
                subtitleSync
                  .save(ms)
                  .catch(() => toast.error(t("web.settings.subtitleAppearance.timing.saveFailed")))
              }
            />
          )}
        </SettingRow>
      </SettingsGroup>
    </div>
  );
}

const SUBTITLE_OFFSET_STEP_MS = 100;

/** The signed offset number ("+100", "−100", "0") the offset message wraps with its unit. */
function formatSubtitleOffset(ms: number): string {
  if (ms === 0) return numberText(0);
  return `${ms > 0 ? "+" : "−"}${numberText(Math.abs(ms))}`;
}

function SubtitleOffsetControl({
  labelId,
  descriptionId,
  valueMs,
  disabled,
  onChange,
}: {
  labelId: string;
  descriptionId: string;
  valueMs: number;
  disabled: boolean;
  onChange: (ms: number) => void;
}) {
  const t = useT();
  return (
    <div
      role="group"
      aria-labelledby={labelId}
      aria-describedby={descriptionId}
      className="flex items-center gap-1"
    >
      <Button
        variant="outline"
        size="icon"
        aria-label={t("web.settings.subtitleAppearance.timing.earlier", {
          ms: SUBTITLE_OFFSET_STEP_MS,
        })}
        disabled={disabled || valueMs <= -SUBTITLE_SYNC_MAX_MS}
        onClick={() => onChange(valueMs - SUBTITLE_OFFSET_STEP_MS)}
      >
        <Minus className="h-4 w-4" />
      </Button>
      <output
        aria-live="polite"
        className="min-w-[5.5rem] text-center font-mono text-sm tabular-nums"
      >
        {t("web.settings.subtitleAppearance.timing.offsetValue", {
          offset: formatSubtitleOffset(valueMs),
        })}
      </output>
      <Button
        variant="outline"
        size="icon"
        aria-label={t("web.settings.subtitleAppearance.timing.later", {
          ms: SUBTITLE_OFFSET_STEP_MS,
        })}
        disabled={disabled || valueMs >= SUBTITLE_SYNC_MAX_MS}
        onClick={() => onChange(valueMs + SUBTITLE_OFFSET_STEP_MS)}
      >
        <Plus className="h-4 w-4" />
      </Button>
      <Button
        variant="ghost"
        size="sm"
        disabled={disabled || valueMs === 0}
        onClick={() => onChange(0)}
      >
        {t("web.settings.subtitleAppearance.timing.reset")}
      </Button>
    </div>
  );
}
