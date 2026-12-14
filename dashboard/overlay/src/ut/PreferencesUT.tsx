// ut: test URL and background settings, shown in Settings → Preferences (web)
// and Settings → App (desktop client).
import { useRef, useState, type ChangeEvent, type KeyboardEvent } from "react";

import { showError } from "../app/errorStore";
import { Icon } from "../components/Icon";
import type { IconName } from "../components/iconPaths";
import { Button } from "../components/ui";
import styles from "../views/SettingsView.module.css";
import { useBackgroundSource, useImageLoad } from "./BackgroundUT";
import { useStrings, type StringKey } from "./i18n";
import { deleteLocalImage, saveLocalImage } from "./imageStore";
import {
  BLUR,
  CARD_OPACITY,
  DEFAULT_TEST_URL,
  KEYS,
  LOCAL_IMAGE,
  MASK,
  QUALITY_SAMPLES,
  isValidBackground,
  isValidTestUrl,
  saveSetting,
  useRangeSetting,
  useSetting,
  type RangeSetting,
} from "./settings";

const inputStyle = { flex: "0 1 320px" };
const noteStyle = { margin: 0, padding: "var(--space-8) var(--space-4) 0", fontSize: "var(--text-sm)", color: "var(--text-secondary)" };
const errorStyle = { ...noteStyle, color: "var(--danger)" };

// A text field saved on Enter or blur; invalid input stays in the field with an error.
function UrlField(props: {
  stored: string;
  placeholder: string;
  valid: (value: string) => boolean;
  onSave: (value: string) => void;
  onError: (invalid: boolean) => void;
}) {
  const [draft, setDraft] = useState<string | null>(null);
  const commit = () => {
    if (draft === null) {
      return;
    }
    const value = draft.trim();
    if (value !== "" && !props.valid(value)) {
      props.onError(true);
      return;
    }
    props.onError(false);
    props.onSave(value);
    setDraft(null);
  };
  return (
    <input
      className="input"
      style={inputStyle}
      type="url"
      spellCheck={false}
      placeholder={props.placeholder}
      value={draft ?? props.stored}
      onChange={(event) => setDraft(event.target.value)}
      onBlur={commit}
      onKeyDown={(event: KeyboardEvent<HTMLInputElement>) => {
        if (event.key === "Enter") {
          commit();
        } else if (event.key === "Escape") {
          setDraft(null);
          props.onError(false);
        }
      }}
    />
  );
}

function RangeRow(props: { icon: IconName; label: StringKey; range: RangeSetting; unit: string }) {
  const s = useStrings();
  const value = useRangeSetting(props.range);
  return (
    <div className="settings-row">
      <Icon name={props.icon} size={15} />
      <span className="settings-row-label">{s(props.label)}</span>
      <input
        type="range"
        style={{ flex: "0 1 200px", accentColor: "var(--accent)" }}
        min={props.range.min}
        max={props.range.max}
        step={props.range.step}
        value={value}
        aria-label={s(props.label)}
        onChange={(event) => saveSetting(props.range.key, event.target.value)}
      />
      <span className="nav-row-detail" style={{ minWidth: 44, textAlign: "end" }}>
        {value}
        {props.unit}
      </span>
    </div>
  );
}

export function PreferencesUT() {
  const s = useStrings();
  const storedTestUrl = useSetting(KEYS.testUrl);
  const storedBackground = useSetting(KEYS.bgUrl).trim();
  const [testUrlInvalid, setTestUrlInvalid] = useState(false);
  const [backgroundInvalid, setBackgroundInvalid] = useState(false);
  const fileRef = useRef<HTMLInputElement>(null);
  const status = useImageLoad(useBackgroundSource());
  const isLocal = storedBackground === LOCAL_IMAGE;

  const pickFile = (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    event.target.value = "";
    if (!file) {
      return;
    }
    saveLocalImage(file)
      .then(() => {
        saveSetting(KEYS.bgLocalVersion, String(Date.now()));
        saveSetting(KEYS.bgUrl, LOCAL_IMAGE);
        setBackgroundInvalid(false);
      })
      .catch(showError);
  };

  const removeBackground = () => {
    saveSetting(KEYS.bgUrl, null);
    saveSetting(KEYS.bgLocalVersion, null);
    setBackgroundInvalid(false);
    deleteLocalImage().catch(() => {});
  };

  return (
    <>
      <div>
        <div className="list-section-title">{s("URL test")}</div>
        <div className={styles.settingsList}>
          <div className="settings-row">
            <Icon name="speed" size={15} />
            <span className="settings-row-label">{s("Test URL")}</span>
            <UrlField
              stored={storedTestUrl || DEFAULT_TEST_URL}
              placeholder={DEFAULT_TEST_URL}
              valid={isValidTestUrl}
              onSave={(value) => saveSetting(KEYS.testUrl, value === DEFAULT_TEST_URL ? null : value)}
              onError={setTestUrlInvalid}
            />
            <Button
              size="small"
              title={s("Reset to default")}
              aria-label={s("Reset to default")}
              disabled={storedTestUrl === ""}
              onClick={() => {
                saveSetting(KEYS.testUrl, null);
                setTestUrlInvalid(false);
              }}
            >
              <Icon name="undo" size={14} />
            </Button>
          </div>
          <RangeRow icon="network_check" label="Quality samples" range={QUALITY_SAMPLES} unit="" />
        </div>
        {testUrlInvalid && <p style={errorStyle}>{s("Invalid URL")}</p>}
        <p style={noteStyle}>{s("Test URL note")}</p>
        <p style={noteStyle}>{s("Quality samples note")}</p>
      </div>
      <div>
        <div className="list-section-title">{s("Background")}</div>
        <div className={styles.settingsList}>
          <div className="settings-row">
            <Icon name="open_in_new" size={15} />
            <span className="settings-row-label">{s("Background image URL")}</span>
            <UrlField
              key={isLocal ? "local" : "url"}
              stored={isLocal ? "" : storedBackground}
              placeholder={isLocal ? s("Local image") : "https://…"}
              valid={isValidBackground}
              onSave={(value) => {
                if (value !== "" || !isLocal) {
                  saveSetting(KEYS.bgUrl, value === "" ? null : value);
                }
              }}
              onError={setBackgroundInvalid}
            />
          </div>
          <div className="settings-row">
            <Icon name="upload_file" size={15} />
            <span className="settings-row-label">{s("Local image")}</span>
            <input ref={fileRef} type="file" accept="image/*" hidden onChange={pickFile} />
            <Button size="small" onClick={() => fileRef.current?.click()}>
              {s("Choose image")}
            </Button>
            <Button size="small" variant="danger" disabled={storedBackground === ""} onClick={removeBackground}>
              {s("Remove background")}
            </Button>
          </div>
          <RangeRow icon="visibility" label="Card opacity" range={CARD_OPACITY} unit="%" />
          <RangeRow icon="tune" label="Background blur" range={BLUR} unit="px" />
          <RangeRow icon="dark_mode" label="Background mask" range={MASK} unit="%" />
        </div>
        {backgroundInvalid && <p style={errorStyle}>{s("Invalid URL")}</p>}
        {status === "failed" && <p style={errorStyle}>{s("Image failed to load")}</p>}
        <p style={noteStyle}>{s("Background note")}</p>
      </div>
    </>
  );
}
