// ut: strings of the sing-box-ut additions. Kept out of src/app/translations.ts,
// which upstream changes often (a patch hunk there would conflict).
import { useI18n } from "../app/i18n";

const STRINGS = {
  "URL test": { "zh-Hans": "测速", "zh-Hant": "測速" },
  "Test URL": { "zh-Hans": "测速地址", "zh-Hant": "測速地址" },
  "Test URL note": {
    en: "Used for single nodes and selector groups. A urltest group keeps the url from its own configuration.",
    "zh-Hans": "用于单个节点和 selector 组。urltest 组仍使用它自己配置里的 url。",
    "zh-Hant": "用於單個節點和 selector 組。urltest 組仍使用它自己設定裡的 url。",
  },
  "Invalid URL": { "zh-Hans": "地址无效（需要 http:// 或 https://）", "zh-Hant": "地址無效（需要 http:// 或 https://）" },
  "Reset to default": { "zh-Hans": "恢复默认", "zh-Hant": "恢復預設" },
  Save: { "zh-Hans": "保存", "zh-Hant": "儲存" },
  Background: { "zh-Hans": "背景", "zh-Hant": "背景" },
  "Background image URL": { "zh-Hans": "背景图片地址", "zh-Hant": "背景圖片地址" },
  "Local image": { "zh-Hans": "本地图片", "zh-Hant": "本機圖片" },
  "Choose image": { "zh-Hans": "选择图片", "zh-Hant": "選擇圖片" },
  "Remove background": { "zh-Hans": "移除背景", "zh-Hant": "移除背景" },
  "Background note": {
    en: "The settings below apply once the image has loaded.",
    "zh-Hans": "图片加载成功后，下面的设置才生效。",
    "zh-Hant": "圖片載入成功後，下面的設定才生效。",
  },
  "Image failed to load": { "zh-Hans": "图片加载失败", "zh-Hant": "圖片載入失敗" },
  "Card opacity": { "zh-Hans": "卡片不透明度", "zh-Hant": "卡片不透明度" },
  "Background blur": { "zh-Hans": "背景模糊", "zh-Hant": "背景模糊" },
  "Background mask": { "zh-Hans": "背景遮罩", "zh-Hant": "背景遮罩" },
} satisfies Record<string, { en?: string; "zh-Hans": string; "zh-Hant": string }>;

export type StringKey = keyof typeof STRINGS;

export function useStrings(): (key: StringKey) => string {
  const { language } = useI18n();
  return (key) => {
    const entry: { en?: string; "zh-Hans": string; "zh-Hant": string } = STRINGS[key];
    if (language === "zh-Hans" || language === "zh-Hant") {
      return entry[language];
    }
    return entry.en ?? key;
  };
}
