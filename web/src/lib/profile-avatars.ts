import type { components } from "@/api/v2/schema";
import { t } from "@/i18n";
import { Profile } from "@/api/types";

// The original 40 presets are safe on servers that support farm avatars
// but predate catalog discovery.
const groups = {
  animals: [
    "cow",
    "hen",
    "pig",
    "sheep",
    "horse",
    "sheepdog",
    "cat",
    "duck",
    "goat",
    "donkey",
    "rabbit",
    "alpaca",
  ],
  farmers: [
    "bea",
    "otis",
    "june",
    "kit",
    "dev",
    "rosa",
    "max",
    "malik",
    "hana",
    "samir",
    "lou",
    "amina",
    "tala",
    "luis",
    "mei",
    "arun",
  ],
  harvest: ["corn", "pumpkin", "apple", "carrot"],
  buildings: ["barn", "silo", "windmill", "farmhouse"],
  machines: ["tractor", "harvester", "pickup", "loader"],
} as const;

type Category = keyof typeof groups;
type Icon = (typeof groups)[Category][number];

function preset(icon: Icon) {
  const id = `farm-${icon}`;
  return {
    id,
    get label() {
      return t(`profiles.farm.${icon}`);
    },
    url: `/profile-avatars/${id}.png`,
  };
}

export const legacyAvatarCategories = (Object.keys(groups) as Category[]).map((id) => ({
  id,
  get label() {
    return t(`profiles.farm.${id}`);
  },
  presets: groups[id].map(preset),
}));

export function avatarPresetRef(id: string) {
  return `preset:${id}`;
}

const presetID = /^farm-[a-z0-9]+(?:-[a-z0-9]+)*$/;

export function parseProfileAvatarPresetRef(ref: string | undefined | null) {
  const id = ref?.replace(/^preset:/, "");
  return id && presetID.test(id) ? id : "";
}

function hasText(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

// The signed picture. A server without image_url has only the public path, and
// any other address is ignored so a response cannot name another origin.
function pictureURL(preset: components["schemas"]["AvatarPreset"]) {
  const signed = preset.image_url;
  return hasText(signed) && signed.startsWith(`/api/v2/profile-avatars/${preset.id}.`)
    ? signed
    : preset.url;
}

// Keep the fallback atomic. A malformed response must not send the browser
// to a different origin or leave a half-working picker.
export function avatarCategories(catalog: components["schemas"]["AvatarCatalog"]) {
  const categories = catalog?.categories;
  if (!Array.isArray(categories) || !categories.length) return legacyAvatarCategories;
  const categoryIDs = new Set<string>();
  const presetIDs = new Set<string>();
  for (const category of categories) {
    if (
      !hasText(category?.id) ||
      categoryIDs.has(category.id) ||
      !hasText(category.label) ||
      !Array.isArray(category.presets) ||
      !category.presets.length
    )
      return legacyAvatarCategories;
    categoryIDs.add(category.id);
    for (const preset of category.presets) {
      if (
        !hasText(preset?.id) ||
        !presetID.test(preset.id) ||
        presetIDs.has(preset.id) ||
        !hasText(preset.label) ||
        preset.url !== `/profile-avatars/${preset.id}.png`
      )
        return legacyAvatarCategories;
      presetIDs.add(preset.id);
    }
  }
  return categories.map((category) => ({
    ...category,
    presets: category.presets.map((preset) => ({ ...preset, url: pictureURL(preset) })),
  }));
}

export interface ProfileAvatarPreset {
  id: string;
  label: string;
  previewUrl: string;
  styleId: string;
}

export interface ProfileAvatarStyleOption {
  id: string;
  label: string;
  summary: string;
}

export const PROFILE_AVATAR_STYLES: ProfileAvatarStyleOption[] = [
  {
    id: "identicon",
    get label() {
      return t("web.profiles.helpers.avatar.style.identicon.label");
    },
    get summary() {
      return t("web.profiles.helpers.avatar.style.identicon.summary");
    },
  },
  {
    id: "initials",
    get label() {
      return t("web.profiles.helpers.avatar.style.initials.label");
    },
    get summary() {
      return t("web.profiles.helpers.avatar.style.initials.summary");
    },
  },
  {
    id: "bottts-neutral",
    get label() {
      return t("web.profiles.helpers.avatar.style.botttsNeutral.label");
    },
    get summary() {
      return t("web.profiles.helpers.avatar.style.botttsNeutral.summary");
    },
  },
  {
    id: "fun-emoji",
    get label() {
      return t("web.profiles.helpers.avatar.style.funEmoji.label");
    },
    get summary() {
      return t("web.profiles.helpers.avatar.style.funEmoji.summary");
    },
  },
  {
    id: "pixel-art-neutral",
    get label() {
      return t("web.profiles.helpers.avatar.style.pixelArtNeutral.label");
    },
    get summary() {
      return t("web.profiles.helpers.avatar.style.pixelArtNeutral.summary");
    },
  },
];

export function diceBearPresetId(styleId: string, seed: string) {
  return `dicebear:${styleId}:${seed}`;
}

export function buildDiceBearAvatarUrl(styleId: string, seed: string, size = 128) {
  const query = new URLSearchParams({
    seed,
    size: String(size),
    radius: "24",
    backgroundType: "gradientLinear",
  });
  return `https://api.dicebear.com/9.x/${styleId}/svg?${query.toString()}`;
}

export function parseDiceBearPresetId(presetId: string | null | undefined) {
  if (!presetId || !presetId.startsWith("dicebear:")) {
    return null;
  }
  const parts = presetId.split(":");
  if (parts.length !== 3) {
    return null;
  }
  const styleId = parts[1];
  const seed = parts[2];
  if (!styleId || !seed) {
    return null;
  }
  if (!PROFILE_AVATAR_STYLES.some((style) => style.id === styleId) || seed.trim() === "") {
    return null;
  }
  return { styleId, seed };
}

export function buildProfileAvatarPresetBatch(styleId: string, batch = 0): ProfileAvatarPreset[] {
  const normalizedStyle = PROFILE_AVATAR_STYLES.some((style) => style.id === styleId)
    ? styleId
    : (PROFILE_AVATAR_STYLES[0]?.id ?? "identicon");

  return Array.from({ length: PROFILE_AVATAR_OPTION_COUNT }, (_, index) => {
    const adjective =
      PROFILE_AVATAR_SEED_ADJECTIVES[
        (batch * 7 + index * 3 + normalizedStyle.length) % PROFILE_AVATAR_SEED_ADJECTIVES.length
      ];
    const noun =
      PROFILE_AVATAR_SEED_NOUNS[
        (batch * 11 + index * 5 + normalizedStyle.length * 2) % PROFILE_AVATAR_SEED_NOUNS.length
      ];
    return createDiceBearPreset(normalizedStyle, `${adjective}-${noun}`);
  });
}

export function resolveProfileAvatarPreset(
  avatarRef: string | null | undefined,
): ProfileAvatarPreset | null {
  if (!avatarRef) {
    return null;
  }
  const diceBear = parseDiceBearPresetId(avatarRef);
  if (diceBear) {
    return createDiceBearPreset(diceBear.styleId, diceBear.seed);
  }
  return LEGACY_PROFILE_AVATAR_PRESETS.find((preset) => preset.id === avatarRef) ?? null;
}

export function resolveProfileAvatarImage(profile: Pick<Profile, "avatar_url"> | null | undefined) {
  return profile?.avatar_url ?? "";
}

const LEGACY_PROFILE_AVATAR_PRESETS: ProfileAvatarPreset[] = [
  {
    id: "avatar-1",
    get label() {
      return t("web.profiles.helpers.avatar.legacy.skyFox");
    },
    previewUrl: "/profile-avatars/avatar-1.svg",
    styleId: "legacy",
  },
  {
    id: "avatar-2",
    get label() {
      return t("web.profiles.helpers.avatar.legacy.cometCat");
    },
    previewUrl: "/profile-avatars/avatar-2.svg",
    styleId: "legacy",
  },
  {
    id: "avatar-3",
    get label() {
      return t("web.profiles.helpers.avatar.legacy.starBear");
    },
    previewUrl: "/profile-avatars/avatar-3.svg",
    styleId: "legacy",
  },
  {
    id: "avatar-4",
    get label() {
      return t("web.profiles.helpers.avatar.legacy.neonPup");
    },
    previewUrl: "/profile-avatars/avatar-4.svg",
    styleId: "legacy",
  },
  {
    id: "avatar-5",
    get label() {
      return t("web.profiles.helpers.avatar.legacy.orbitBunny");
    },
    previewUrl: "/profile-avatars/avatar-5.svg",
    styleId: "legacy",
  },
  {
    id: "avatar-6",
    get label() {
      return t("web.profiles.helpers.avatar.legacy.solarOwl");
    },
    previewUrl: "/profile-avatars/avatar-6.svg",
    styleId: "legacy",
  },
  {
    id: "avatar-7",
    get label() {
      return t("web.profiles.helpers.avatar.legacy.novaGecko");
    },
    previewUrl: "/profile-avatars/avatar-7.svg",
    styleId: "legacy",
  },
  {
    id: "avatar-8",
    get label() {
      return t("web.profiles.helpers.avatar.legacy.pixelPenguin");
    },
    previewUrl: "/profile-avatars/avatar-8.svg",
    styleId: "legacy",
  },
];

const PROFILE_AVATAR_SEED_ADJECTIVES = [
  "cosmic",
  "jelly",
  "starlight",
  "mango",
  "bubble",
  "neon",
  "marble",
  "comet",
  "snappy",
  "pepper",
  "glimmer",
  "ripple",
  "pocket",
  "candy",
  "ember",
  "mochi",
  "sprout",
  "twinkle",
  "whiz",
  "plasma",
  "mint",
  "velvet",
  "crunchy",
  "sunbeam",
  "toffee",
  "splash",
  "boomer",
  "lunar",
  "fizzy",
  "biscuit",
  "rocket",
  "cobalt",
];

const PROFILE_AVATAR_SEED_NOUNS = [
  "otter",
  "rocket",
  "fox",
  "cookie",
  "gecko",
  "bunny",
  "penguin",
  "puffin",
  "tiger",
  "panda",
  "saturn",
  "wizard",
  "skater",
  "nebula",
  "robot",
  "pirate",
  "meteor",
  "sprite",
  "pebble",
  "nova",
  "dragon",
  "donut",
  "parrot",
  "panther",
  "goblin",
  "muffin",
  "laser",
  "pickle",
  "falcon",
  "sunset",
  "toaster",
  "bandit",
];

const PROFILE_AVATAR_OPTION_COUNT = 18;

function titleCase(value: string) {
  return value.replace(/\b\w/g, (char) => char.toUpperCase());
}

function createDiceBearPreset(styleId: string, seed: string): ProfileAvatarPreset {
  return {
    id: diceBearPresetId(styleId, seed),
    label: titleCase(seed.replace(/-/g, " ")),
    previewUrl: buildDiceBearAvatarUrl(styleId, seed),
    styleId,
  };
}
