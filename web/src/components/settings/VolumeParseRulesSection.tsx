import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Plus, RotateCcw, Sliders, Trash2 } from "lucide-react";
import { settingAPI } from "../../api/client";
import { useAuthStore } from "../../stores/authStore";
import commonStyles from "./SettingsComponents.module.css";
import styles from "./VolumeParseRulesSection.module.css";

export interface VolumeParseRule {
  id: string;
  name: string;
  pattern: string;
  unit: "volume" | "chapter";
  numbering: "extracted" | "sequential";
  enabled: boolean;
}

const DEFAULT_RULES: VolumeParseRule[] = [
  {
    id: "builtin-chapter-range-bundle",
    name: "회차 묶음 범위 (예: 001-025 → 순차 권수)",
    pattern: String.raw`(?i)(?:^|[\s._\-\[(])(?P<start>\d+)\s*[-~]\s*(?P<end>\d+)(?:$|[\s._\-\])])`,
    unit: "volume",
    numbering: "sequential",
    enabled: true,
  },
];

function toJsRegExp(goPattern: string): RegExp {
  let flags = "";
  let body = goPattern;
  if (body.startsWith("(?i)")) {
    flags += "i";
    body = body.slice(4);
  }
  // Convert Go named groups (?P<name>...) to JS named groups (?<name>...)
  body = body.replace(/\(\?P<([^>]+)>/g, "(?<$1>");
  return new RegExp(body, flags);
}

function previewRuleMatch(
  filename: string,
  rules: VolumeParseRule[],
): { rule: VolumeParseRule; summary: string } | null {
  const stem = filename.trim().replace(/\.[^./\\]+$/, "");
  if (!stem) return null;

  const ordered = [
    ...rules.filter((r) => r.enabled && !r.id.startsWith("builtin-")),
    ...rules.filter((r) => r.enabled && r.id.startsWith("builtin-")),
  ];

  for (const rule of ordered) {
    try {
      const re = toJsRegExp(rule.pattern);
      const match = re.exec(stem);
      if (!match) continue;
      const groups = match.groups ?? {};
      if (groups.start !== undefined && groups.end !== undefined) {
        const s = Number.parseInt(groups.start, 10);
        const e = Number.parseInt(groups.end, 10);
        if (!Number.isFinite(s) || !Number.isFinite(e) || e <= s) continue;
      }
      if (rule.numbering === "sequential") {
        const rangeHint =
          groups.start && groups.end ? ` (${groups.start}-${groups.end})` : "";
        return { rule, summary: `+1 (${rule.unit})${rangeHint}` };
      }
      const extracted =
        groups.volume ?? groups.chapter ?? groups.number ?? groups.start ?? match[1] ?? "";
      if (extracted) {
        return { rule, summary: `#${Number.parseInt(extracted, 10)} (${rule.unit})` };
      }
    } catch {
      // Invalid JS regex syntax; server Go regexp validates on save
    }
  }
  return null;
}

export function VolumeParseRulesSection({
  onStatus,
}: {
  onStatus?: (status: { type: "success" | "error" | "info"; message: string }) => void;
}) {
  const { t } = useTranslation();
  const user = useAuthStore((state) => state.user);
  const isMaster = user?.role === "MASTER";

  const [rules, setRules] = useState<VolumeParseRule[]>(DEFAULT_RULES);
  const [newName, setNewName] = useState("");
  const [newPattern, setNewPattern] = useState("");
  const [newUnit, setNewUnit] = useState<"volume" | "chapter">("volume");
  const [newNumbering, setNewNumbering] = useState<"extracted" | "sequential">("extracted");
  const [testInput, setTestInput] = useState("1인 방송의 전설이 되다 001-025.zip");
  const [isSaving, setIsSaving] = useState(false);

  useEffect(() => {
    let mounted = true;
    const load = async () => {
      try {
        const data = await settingAPI.list();
        if (!mounted || !data?.volume_parse_rules) return;
        const parsed = JSON.parse(data.volume_parse_rules) as VolumeParseRule[];
        if (Array.isArray(parsed)) {
          setRules(parsed);
        }
      } catch (err) {
        console.error("Failed to load volume_parse_rules:", err);
      }
    };
    void load();
    return () => {
      mounted = false;
    };
  }, []);

  const persistRules = async (nextRules: VolumeParseRule[]) => {
    setIsSaving(true);
    try {
      await settingAPI.update("volume_parse_rules", { value: JSON.stringify(nextRules) });
      setRules(nextRules);
      onStatus?.({ type: "success", message: t("settings.libraries.toast.saved") });
    } catch (error) {
      console.error("Failed to save volume_parse_rules:", error);
      const apiErr =
        typeof error === "object" &&
        error !== null &&
        "response" in error &&
        typeof (error as { response?: { data?: { error?: string } } }).response?.data?.error === "string"
          ? (error as { response: { data: { error: string } } }).response.data.error
          : t("settings.libraries.toast.save_failed");
      onStatus?.({ type: "error", message: apiErr });
    } finally {
      setIsSaving(false);
    }
  };

  const handleToggleRule = (id: string) => {
    if (!isMaster || isSaving) return;
    const next = rules.map((r) => (r.id === id ? { ...r, enabled: !r.enabled } : r));
    void persistRules(next);
  };

  const handleDeleteRule = (id: string) => {
    if (!isMaster || isSaving) return;
    const next = rules.filter((r) => r.id !== id);
    void persistRules(next);
  };

  const handleAddRule = () => {
    if (!isMaster || isSaving) return;
    const trimmedName = newName.trim();
    const trimmedPattern = newPattern.trim();
    if (!trimmedName || !trimmedPattern) return;

    const next: VolumeParseRule[] = [
      ...rules,
      {
        id: `custom-${Date.now()}`,
        name: trimmedName,
        pattern: trimmedPattern,
        unit: newUnit,
        numbering: newNumbering,
        enabled: true,
      },
    ];
    void persistRules(next).then(() => {
      setNewName("");
      setNewPattern("");
    });
  };

  const handleResetDefaults = () => {
    if (!isMaster || isSaving) return;
    void persistRules(DEFAULT_RULES);
  };

  const previewResult = useMemo(() => previewRuleMatch(testInput, rules), [testInput, rules]);

  return (
    <div className={`${commonStyles.settingsSection} ${styles.section}`}>
      <div className={styles.headerRow}>
        <div className={commonStyles.sectionTitle}>
          <Sliders size={18} />
          <h3>{t("settings.libraries.metadata_rules.title", { defaultValue: "메타데이터 인식 규칙" })}</h3>
        </div>
        {isMaster && (
          <button
            type="button"
            onClick={handleResetDefaults}
            disabled={isSaving}
            className={`${commonStyles.settingsSelect} ${styles.resetButton}`}
          >
            <RotateCcw size={14} />
            {t("settings.libraries.metadata_rules.reset", { defaultValue: "기본값 복원" })}
          </button>
        )}
      </div>

      {isMaster && (
        <div className={styles.addForm}>
          <input
            type="text"
            value={newName}
            onChange={(e) => setNewName(e.target.value)}
            placeholder={t("settings.libraries.metadata_rules.name_placeholder", { defaultValue: "규칙 이름 (예: Book 접두사)" })}
            className={commonStyles.settingsInput}
          />
          <input
            type="text"
            value={newPattern}
            onChange={(e) => setNewPattern(e.target.value)}
            placeholder={t("settings.libraries.metadata_rules.pattern_placeholder", {
              defaultValue: "정규식 (예: (?i)Book\\s*(?P<volume>\\d+))",
            })}
            className={`${commonStyles.settingsInput} ${styles.patternInput}`}
          />
          <select
            value={newUnit}
            onChange={(e) => setNewUnit(e.target.value as "volume" | "chapter")}
            className={commonStyles.settingsSelect}
          >
            <option value="volume">{t("settings.libraries.metadata_rules.unit_volume", { defaultValue: "권" })}</option>
            <option value="chapter">{t("settings.libraries.metadata_rules.unit_chapter", { defaultValue: "화" })}</option>
          </select>
          <select
            value={newNumbering}
            onChange={(e) => setNewNumbering(e.target.value as "extracted" | "sequential")}
            className={commonStyles.settingsSelect}
          >
            <option value="extracted">
              {t("settings.libraries.metadata_rules.mode_extracted", { defaultValue: "번호 추출" })}
            </option>
            <option value="sequential">
              {t("settings.libraries.metadata_rules.mode_sequential", { defaultValue: "순차 (+1)" })}
            </option>
          </select>
          <button
            type="button"
            onClick={handleAddRule}
            disabled={isSaving || !newName.trim() || !newPattern.trim()}
            className={`${commonStyles.settingsSelect} ${styles.addBtn}`}
          >
            <Plus size={14} />
            {t("settings.libraries.metadata_rules.add", { defaultValue: "규칙 추가" })}
          </button>
        </div>
      )}

      <div className={styles.ruleList}>
        {rules.map((rule) => (
          <div key={rule.id} className={styles.ruleItem}>
            <label className={styles.ruleToggle}>
              <input
                type="checkbox"
                checked={rule.enabled}
                disabled={!isMaster || isSaving}
                onChange={() => handleToggleRule(rule.id)}
              />
              <span className={styles.ruleName}>{rule.name}</span>
            </label>
            <code className={styles.rulePattern}>{rule.pattern}</code>
            <div className={styles.ruleMeta}>
              <span className={styles.badge}>
                {rule.unit === "chapter"
                  ? t("settings.libraries.metadata_rules.unit_chapter", { defaultValue: "화" })
                  : t("settings.libraries.metadata_rules.unit_volume", { defaultValue: "권" })}
              </span>
              <span className={styles.badge}>
                {rule.numbering === "sequential"
                  ? t("settings.libraries.metadata_rules.mode_sequential", { defaultValue: "순차 (+1)" })
                  : t("settings.libraries.metadata_rules.mode_extracted", { defaultValue: "번호 추출" })}
              </span>
              {isMaster && (
                <button
                  type="button"
                  onClick={() => handleDeleteRule(rule.id)}
                  disabled={isSaving}
                  className={styles.deleteBtn}
                  aria-label={t("common.delete")}
                  title={t("common.delete")}
                >
                  <Trash2 size={14} />
                </button>
              )}
            </div>
          </div>
        ))}
      </div>

      <div className={styles.testerBox}>
        <label className={styles.testerLabel}>
          {t("settings.libraries.metadata_rules.tester_label", { defaultValue: "규칙 테스트 (파일명 입력)" })}
        </label>
        <input
          type="text"
          value={testInput}
          onChange={(e) => setTestInput(e.target.value)}
          className={commonStyles.settingsInput}
          placeholder="1인 방송의 전설이 되다 001-025.zip"
        />
        <div className={styles.testerResult}>
          {previewResult
            ? `${previewResult.rule.name} → ${previewResult.summary}`
            : t("settings.libraries.metadata_rules.tester_no_match", {
                defaultValue: "일치하는 사용자/범위 규칙 없음 (기본 권/화 파서 적용)",
              })}
        </div>
      </div>
    </div>
  );
}
