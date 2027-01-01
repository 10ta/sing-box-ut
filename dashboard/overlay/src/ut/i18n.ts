// ut: strings of the sing-box-ut additions. Kept out of src/app/translations.ts,
// which upstream changes often (a patch hunk there would conflict).
import { useI18n } from "../app/i18n";

const STRINGS = {
  "URL test": { "zh-Hans": "测速", "zh-Hant": "測速" },
  "Test URL": { "zh-Hans": "测速地址", "zh-Hant": "測速地址" },
  "Test URL note": {
    en: "Empty: experimental.ut_urltest_url of the configuration, as in every client. A URL set here applies to tests from this browser, for single nodes and selector groups. A urltest group keeps the url from its own configuration.",
    "zh-Hans": "留空：用配置里的 experimental.ut_urltest_url，和其他客户端一致。在这里填写的地址只对从这个浏览器发起的测速生效，用于单个节点和 selector 组。urltest 组仍使用它自己配置里的 url。",
    "zh-Hant": "留空：使用設定裡的 experimental.ut_urltest_url，與其他客戶端一致。在這裡填寫的網址只對從這個瀏覽器發起的測速生效，用於單個節點和 selector 組。urltest 組仍使用它自己設定裡的 url。",
  },
  "From the configuration": { "zh-Hans": "跟随配置", "zh-Hant": "跟隨設定" },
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
  "Quality test": { "zh-Hans": "质量测试", "zh-Hant": "品質測試" },
  "Quality samples": { "zh-Hans": "质量测试次数", "zh-Hant": "品質測試次數" },
  "Quality samples note": {
    en: "A quality test sends this many requests to each node and shows the median delay and the share that failed; the colour follows the 90th percentile plus a penalty for failures. Click a node's delay to test it, or the group's quality button to test every node.",
    "zh-Hans": "质量测试对每个节点发送这么多次请求，显示中位延迟和失败比例；颜色按 p90 延迟加失败惩罚计算。点节点上的延迟测试该节点，点组标题栏的质量测试按钮测整组。",
    "zh-Hant": "品質測試對每個節點發送這麼多次請求，顯示中位延遲和失敗比例；顏色依 p90 延遲加失敗懲罰計算。點節點上的延遲測試該節點，點群組標題列的品質測試按鈕測整組。",
  },
  "Click for a quality test": { "zh-Hans": "点击进行质量测试", "zh-Hant": "點擊進行品質測試" },
  Failed: { "zh-Hans": "失败", "zh-Hant": "失敗" },
  Median: { "zh-Hans": "中位", "zh-Hant": "中位" },
  Jitter: { "zh-Hans": "抖动", "zh-Hant": "抖動" },
  Degraded: {
    en: "Degraded: left out by urltest groups with ut_quality and by ut_balance",
    "zh-Hans": "已劣化：带 ut_quality 的 urltest 组和 ut_balance 不会选用",
    "zh-Hant": "已劣化：帶 ut_quality 的 urltest 組和 ut_balance 不會選用",
  },
  "Route check": { "zh-Hans": "通路检查", "zh-Hant": "通路檢查" },
  "Probes per route": {
    en: "probes per route: round trip · packet loss",
    "zh-Hans": "个探测包/条通路：往返 · 丢包",
    "zh-Hant": "個探測封包/條通路：往返 · 丟包",
  },
  "Route in use": { "zh-Hans": "当前通路", "zh-Hant": "目前通路" },
  "Fresh routes": { "zh-Hans": "新试通路", "zh-Hant": "新試通路" },
  "Moved to a fresh route": {
    en: "New connections moved to a fresh route; the old one closes once idle",
    "zh-Hans": "新连接已换到新通路，旧通路空闲后关闭",
    "zh-Hant": "新連線已換到新通路，舊通路閒置後關閉",
  },
  "Kept the route in use": { "zh-Hans": "保持当前通路", "zh-Hant": "保持目前通路" },
  Moves: { en: "Moves so far", "zh-Hans": "累计切换", "zh-Hant": "累計切換" },
} satisfies Record<string, { en?: string; "zh-Hans": string; "zh-Hant": string }>;

export type StringKey = keyof typeof STRINGS;

export function useStrings(): (key: StringKey) => string {
  const { language } = useI18n();
  return (key) => {
    const entry: { en?: string; "zh-Hans": string; "zh-Hant": string } = STRINGS[key];
    if (language === "zh-Hans") {
      return entry["zh-Hans"];
    }
    if (language === "zh-Hant" || language === "zh-HK") {
      return entry["zh-Hant"];
    }
    return entry.en ?? key;
  };
}
