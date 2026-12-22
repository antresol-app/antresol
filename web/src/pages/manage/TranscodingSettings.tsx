// «Настройки сервера → Обработка → Перекодирование»: what re-encodes video (the GPU's
// backend or the CPU), the render node of VA-API, HDR tone mapping and HEVC
// output. A change is in effect at once for new playback; «Сейчас» names what
// the server picked, with the reason under it only when the GPU does not work,
// and «Проверить» runs the test encodes again. Its own endpoint
// (/api/settings/transcoding), not the settings object: until changed here
// the server's VAULT_HWACCEL* apply. «Поиск заставок» is here only when ffmpeg
// cannot analyse episodes (no chromaprint).
import { useEffect, useState } from "react";
import {
  getTranscoding,
  probeTranscoding,
  saveTranscoding,
  errorText,
} from "../../api/client";
import type {
  HWProblem,
  TranscodingMode,
  TranscodingSettings as Values,
  TranscodingView,
} from "../../api/types";
import { locale, useT } from "../../i18n";
import { GroupedSection, ListRow, ListSelectRow } from "../../ui/List";
import { Select } from "../../ui/Select";
import { Toggle } from "../../ui/Toggle";
import { GpuHint, gpuProbeFailed } from "../../components/storage/GpuHint";
import { Spinner } from "../../ui/Spinner";
import m from "./Manage.module.css";

/** The one-line reason of a failed test encode («О сервере», «Сейчас»). */
export function problemLine(p: HWProblem, t: ReturnType<typeof useT>): string {
  switch (p.kind) {
    case "permission":
      return p.gid && p.gid > 0
        ? t("settings.tc.problem.permission", { device: p.device ?? "", gid: p.gid })
        : t("settings.tc.problem.permissionNoGid", { device: p.device ?? "" });
    case "noDevice":
      return t("settings.tc.problem.noDevice", { device: p.device ?? "" });
    case "driver":
      return p.driver
        ? t("settings.tc.problem.driverNamed", { driver: p.driver })
        : t("settings.tc.problem.driver");
    case "nvidia":
      return t("settings.tc.problem.nvidia");
    case "encoder":
      return t("settings.tc.problem.encoder", { encoder: p.encoder ?? "" });
    case "timeout":
      return t("settings.tc.problem.timeout");
  }
  return t("settings.tc.problem.unknown");
}

/** What is wrong with the GPU, '' when it works or was turned off. */
export function statusProblem(
  v: TranscodingView,
  t: ReturnType<typeof useT>,
): string {
  const s = v.status;
  if (s.mode === "none") {
    if (s.requested === "none") return "";
    if (s.problem) {
      // the reason stands on its own, as a sentence
      const why = problemLine(s.problem, t);
      return t("settings.tc.status.cpuWhy", { why: why.charAt(0).toLocaleUpperCase(locale()) + why.slice(1) });
    }
    if (gpuProbeFailed(s)) return t("settings.tc.status.cpuFailed");
    if (v.devices.length === 0) return t("settings.tc.status.cpuNoDevice");
    return t("settings.tc.status.cpu");
  }
  const own = s.probes.find((p) => p.mode === s.mode);
  if (own && !own.ok)
    return s.problem
      ? t("settings.tc.status.gpuFailedWhy", { name: s.name, why: problemLine(s.problem, t) })
      : t("settings.tc.status.gpuFailed", { name: s.name });
  return "";
}

/** The same in one line, for the pages that only name it (the setup, «О сервере», «Состояние»). */
export const statusLine = (
  v: TranscodingView,
  t: ReturnType<typeof useT>,
): string =>
  statusProblem(v, t) ||
  (v.status.mode === "none"
    ? t("settings.tc.status.cpuChosen")
    : t("settings.tc.status.gpu", { name: v.status.name }));

/** What transcodes now: the GPU's name or the CPU. */
const statusName = (v: TranscodingView, t: ReturnType<typeof useT>): string =>
  v.status.mode === "none" || statusProblem(v, t)
    ? t("settings.tc.status.cpuName")
    : v.status.name;

export function TranscodingSection() {
  const t = useT();
  const [view, setView] = useState<TranscodingView | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    const ac = new AbortController();
    getTranscoding(ac.signal).then(
      setView,
      (e: unknown) =>
        !ac.signal.aborted &&
        setError(errorText(e, t("settings.tc.loadFailed"))),
    );
    return () => ac.abort();
  }, [t]);

  // a change probes the hardware on the server: seconds, so the row says so
  const run = async (call: () => Promise<TranscodingView>) => {
    setBusy(true);
    try {
      setView(await call());
      setError("");
    } catch (e) {
      setError(errorText(e, t("settings.tc.saveFailed")));
    } finally {
      setBusy(false);
    }
  };
  const change = (patch: Partial<Values>) => {
    if (!view) return;
    setView({ ...view, settings: { ...view.settings, ...patch } });
    void run(() => saveTranscoding({ ...view.settings, ...patch }));
  };

  if (!view) {
    return (
      <GroupedSection>
        <ListRow label={t("settings.group.transcoding")}>
          {error ? (
            <span className={m.problem} role="alert">
              {error}
            </span>
          ) : (
            <span className={m.spinnerRow} role="status">
              <Spinner track className={m.spinner} />
            </span>
          )}
        </ListRow>
      </GroupedSection>
    );
  }

  const v = view.settings;
  const modes: { value: TranscodingMode; label: string }[] = [
    { value: "auto", label: t("settings.tc.mode.auto") },
    { value: "qsv", label: "Intel Quick Sync" },
    { value: "vaapi", label: "VA-API" },
    { value: "nvenc", label: "NVIDIA NVENC" },
    { value: "videotoolbox", label: "VideoToolbox" },
    { value: "none", label: t("settings.tc.mode.none") },
  ];
  const devices = [
    {
      value: "",
      label: t("settings.tc.device.first", { device: view.devices[0] ?? "" }),
    },
    ...view.devices.map((d) => ({ value: d, label: d })),
  ];
  const showDevice =
    view.devices.length > 1 && (v.mode === "auto" || v.mode === "vaapi");
  return (
    <>
    <GroupedSection>
      <ListRow
        label={t("settings.tc.mode")}
      >
        <Select
          label={t("settings.tc.mode")}
          placement="bottom-end"
          value={v.mode}
          options={modes}
          disabled={busy}
          onChange={(mode) => change({ mode })}
        />
      </ListRow>
      {showDevice && (
        <ListRow
          label={t("settings.tc.device")}
        >
          <Select
            label={t("settings.tc.device")}
            placement="bottom-end"
            value={v.device}
            options={devices}
            disabled={busy}
            onChange={(device) => change({ device })}
          />
        </ListRow>
      )}
      <ListRow
        label={t("settings.tc.tonemap")}
      >
        <Toggle
          label={t("settings.tc.tonemap")}
          checked={v.tonemap}
          disabled={busy}
          onChange={(tonemap) => change({ tonemap })}
        />
      </ListRow>
      <ListRow label={t("settings.tc.hevc")}>
        <Toggle
          label={t("settings.tc.hevc")}
          checked={v.hevc}
          disabled={busy}
          onChange={(hevc) => change({ hevc })}
        />
      </ListRow>
      <ListRow
        label={t("settings.tc.status")}
        value={busy ? t("settings.tc.probing") : statusName(view, t)}
        status={error || (busy ? undefined : statusProblem(view, t)) || undefined}
        statusTone="warning"
      />
      <ListSelectRow
        tone="accent"
        label={t("settings.tc.probe")}
        disabled={busy}
        onSelect={() => void run(probeTranscoding)}
      />
      {view.fingerprint === false && (
        <ListRow
          label={t("settings.tc.fingerprint")}
          status={t("settings.tc.fingerprint.missing")}
          statusTone="warning"
        />
      )}
      {view.custom && (
        <ListSelectRow
          tone="accent"
          label={t("settings.tc.defaults")}
          disabled={busy}
          onSelect={() => void run(() => saveTranscoding({ reset: true }))}
        />
      )}
    </GroupedSection>
    <GpuHint view={view} />
    </>
  );
}
