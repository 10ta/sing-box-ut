// ut: custom background (image, blur, mask) and translucent cards.
// Mounted once in App.tsx. The page switches only after the image has loaded,
// so a broken URL leaves the dashboard as it was. Tokens: background.css.
import { useEffect, useState, type CSSProperties } from "react";
import { createPortal } from "react-dom";

import { loadLocalImage } from "./imageStore";
import { BLUR, CARD_OPACITY, KEYS, LOCAL_IMAGE, MASK, isValidBackground, useRangeSetting, useSetting } from "./settings";
import "./background.css";

export type LoadStatus = "none" | "loading" | "loaded" | "failed";

// The URL to show: the configured one, or an object URL of the picked file.
export function useBackgroundSource(): string | null {
  const configured = useSetting(KEYS.bgUrl).trim();
  const localVersion = useSetting(KEYS.bgLocalVersion);
  const [localUrl, setLocalUrl] = useState<string | null>(null);
  useEffect(() => {
    if (configured !== LOCAL_IMAGE) {
      setLocalUrl(null);
      return;
    }
    let stale = false;
    let objectUrl: string | null = null;
    loadLocalImage().then(
      (blob) => {
        if (stale) {
          return;
        }
        objectUrl = blob === null ? null : URL.createObjectURL(blob);
        setLocalUrl(objectUrl);
      },
      () => {
        if (!stale) {
          setLocalUrl(null);
        }
      },
    );
    return () => {
      stale = true;
      if (objectUrl !== null) {
        URL.revokeObjectURL(objectUrl);
      }
    };
  }, [configured, localVersion]);
  if (configured === "" || !isValidBackground(configured)) {
    return null;
  }
  return configured === LOCAL_IMAGE ? localUrl : configured;
}

export function useImageLoad(source: string | null): LoadStatus {
  const [state, setState] = useState<{ source: string | null; status: LoadStatus }>({ source: null, status: "none" });
  useEffect(() => {
    if (source === null) {
      return;
    }
    let stale = false;
    const image = new Image();
    image.onload = () => {
      if (!stale) {
        setState({ source, status: "loaded" });
      }
    };
    image.onerror = () => {
      if (!stale) {
        setState({ source, status: "failed" });
      }
    };
    image.src = source;
    return () => {
      stale = true;
      image.onload = null;
      image.onerror = null;
    };
  }, [source]);
  if (source === null) {
    return "none";
  }
  return state.source === source ? state.status : "loading";
}

function cssUrl(source: string): string {
  return `url("${source.replace(/[\\"]/g, "\\$&").replace(/[\n\r]/g, "")}")`;
}

const layerStyle: CSSProperties = {
  position: "fixed",
  inset: 0,
  zIndex: -1,
  overflow: "hidden",
  pointerEvents: "none",
};

export function BackgroundUT() {
  const source = useBackgroundSource();
  const status = useImageLoad(source);
  const cardOpacity = useRangeSetting(CARD_OPACITY);
  const blur = useRangeSetting(BLUR);
  const mask = useRangeSetting(MASK);
  const active = status === "loaded" && source !== null;

  useEffect(() => {
    if (!active) {
      return;
    }
    const root = document.documentElement;
    root.dataset.utBg = "";
    root.style.setProperty("--ut-card-alpha", `${cardOpacity}%`);
    return () => {
      delete root.dataset.utBg;
      root.style.removeProperty("--ut-card-alpha");
    };
  }, [active, cardOpacity]);

  if (!active) {
    return null;
  }
  return createPortal(
    <div aria-hidden="true" style={layerStyle}>
      <div
        style={{
          position: "absolute",
          // Blurring fades the edges; the image overflows to hide that.
          inset: blur > 0 ? -2 * blur : 0,
          backgroundImage: cssUrl(source),
          backgroundPosition: "center",
          backgroundSize: "cover",
          filter: blur > 0 ? `blur(${blur}px)` : undefined,
        }}
      />
      {mask > 0 && (
        <div
          style={{
            position: "absolute",
            inset: 0,
            // The theme's page colour: darkens in dark mode, lightens in light mode.
            background: `color-mix(in srgb, var(--ut-base-bg) ${mask}%, transparent)`,
          }}
        />
      )}
    </div>,
    document.body,
  );
}
