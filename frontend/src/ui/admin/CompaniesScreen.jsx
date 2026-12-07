import { useCallback, useEffect, useRef, useState } from "react";
import { createCompany, disableCompany, listCompanies, updateCompany } from "../../api/auth.js";
import { companyLoginURL, loginSlugIssue, matchingModeOptions, normalizeLoginSlug, normalizeMatchingMode, christinaProffModeOptions, normalizeChristinaProffMode } from "../../features/auth/accessPresentation.js";
import { GhostButton, Modal, PrimaryButton } from "../widgets.jsx";
import { IconCheck } from "../icons.jsx";
import { userFacingError } from "../../features/help/errors.js";

export function CompaniesScreen({ selectedId, onSelect }) {
  const [companies, setCompanies] = useState([]);
  const [name, setName] = useState("");
  const [loginSlug, setLoginSlug] = useState("");
  const [matchingMode, setMatchingMode] = useState("standard");
  const [christinaProffMode, setChristinaProffMode] = useState("standard");
  const [error, setError] = useState("");
  const [disableTarget, setDisableTarget] = useState(null);

  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [saving, setSaving] = useState("");
  const savingRef = useRef(false);
  const loadVersion = useRef(0);

  const reload = useCallback(async () => {
    const version = ++loadVersion.current;
    setLoading(true);
    setLoadError("");
    try {
      const payload = await listCompanies();
      if (version === loadVersion.current) setCompanies(payload.companies || []);
    } catch (err) {
      if (version === loadVersion.current) setLoadError(userFacingError(err, "Не удалось загрузить список компаний."));
    } finally {
      if (version === loadVersion.current) setLoading(false);
    }
  }, []);

  useEffect(() => {
    reload();
    return () => { loadVersion.current += 1; };
  }, [reload]);

  const busy = loading || Boolean(saving) || Boolean(loadError);

  async function save(label, fallback, action) {
    if (busy || savingRef.current) return;
    savingRef.current = true;
    setSaving(label);
    setError("");
    try {
      await action();
    } catch (err) {
      setError(userFacingError(err, fallback));
    } finally {
      savingRef.current = false;
      setSaving("");
    }
  }

  function changeModes(company, matching, christina) {
    return save("Сохраняем настройки…", "Не удалось изменить настройки компании.", async () => {
      const updated = await updateCompany(company.id, company.name, company.login_slug, matching, christina);
      setCompanies((items) => items.map((item) => item.id === company.id ? { ...item, ...updated } : item));
    });
  }

  const createIssue = loginSlugIssue(loginSlug);

  return (
    <section className="animate-enter mx-auto max-w-3xl space-y-4 p-6">
      <h1 className="text-[22px] font-semibold">Компании</h1>
      <form
        data-tour="companies-create"
        className="space-y-3"
        onSubmit={async (event) => {
          event.preventDefault();
          await save("Создаём компанию…", "Не удалось создать компанию.", async () => {
            const company = await createCompany(name, normalizeLoginSlug(loginSlug), matchingMode, christinaProffMode);
            setName("");
            setLoginSlug("");
            setMatchingMode("standard");
            setChristinaProffMode("standard");
            setCompanies((items) => [...items, company]);
          });
        }}
      >
        <fieldset disabled={busy} className="min-w-0 space-y-3">
          <div className="flex flex-col gap-2 sm:flex-row">
            <input className="input flex-1" value={name} onChange={(event) => setName(event.target.value)} placeholder="Название" aria-label="Название" />
            <input
              className="input flex-1 font-mono"
              value={loginSlug}
              onChange={(event) => setLoginSlug(event.target.value)}
              placeholder="Адрес входа, латиницей"
              aria-label="Адрес входа, латиницей"
              autoComplete="off"
              spellCheck={false}
            />
            <PrimaryButton type="submit" disabled={!name.trim() || Boolean(createIssue)}>
              Создать
            </PrimaryButton>
          </div>
          {loginSlug ? (
            <p className="text-[13px] text-[var(--color-ink-soft)]">
              {createIssue || (
                <>
                  Ссылка входа: <span className="font-mono">{companyLoginURL(loginSlug)}</span>
                </>
              )}
            </p>
          ) : (
            <p className="text-[13px] text-[var(--color-ink-faint)]">Первый адрес задаёте вы. Потом его меняет администратор компании.</p>
          )}
          <MatchingModePicker name="create-matching-mode" value={matchingMode} onChange={setMatchingMode} />
          <ChristinaProffModePicker name="create-christina-proff-mode" value={christinaProffMode} onChange={setChristinaProffMode} />
        </fieldset>
      </form>
      {loading || saving ? <p role="status">{saving || "Загружаем компании…"}</p> : null}
      {loadError ? (
        <div role="alert">
          <p>{loadError}</p>
          <GhostButton onClick={reload}>Повторить загрузку</GhostButton>
        </div>
      ) : null}
      {error ? <p role="alert" className="text-[14px] text-[var(--color-danger)]">{error}</p> : null}
      {!loading && !loadError && companies.length === 0 ? <p>Пока нет компаний.</p> : null}
      <ul data-tour="companies-list" className="divide-y divide-[var(--color-line)] rounded-xl border border-[var(--color-line)] bg-[var(--color-surface)]">
        {companies.map((company) => (
          <li key={company.id} className="space-y-3 px-4 py-3">
            <div className="flex items-center justify-between gap-3">
              <button
                type="button"
                className={`text-left font-medium ${company.id === selectedId ? "text-[var(--color-brand-strong)]" : ""}`}
                onClick={() => onSelect(company.id)}
              >
                {company.name}
                {company.disabled_at ? <span className="ml-2 text-[13px] font-normal text-[var(--color-ink-faint)]">выключена</span> : null}
              </button>
              {company.disabled_at ? null : (
                <GhostButton disabled={busy} onClick={() => setDisableTarget(company)}>Выключить</GhostButton>
              )}
            </div>
            {company.login_slug ? (
              <a className="block font-mono text-[13px] text-[var(--color-brand)]" href={companyLoginURL(company.login_slug)}>
                {companyLoginURL(company.login_slug)}
              </a>
            ) : null}
            <MatchingModePicker
              name={`matching-mode-${company.id}`}
              value={normalizeMatchingMode(company.matching_mode)}
              disabled={busy}
              onChange={(mode) => changeModes(company, mode, normalizeChristinaProffMode(company.christina_proff_mode))}
            />
            <ChristinaProffModePicker
              name={`christina-proff-mode-${company.id}`}
              value={normalizeChristinaProffMode(company.christina_proff_mode)}
              disabled={busy}
              onChange={(mode) => changeModes(company, normalizeMatchingMode(company.matching_mode), mode)}
            />
          </li>
        ))}
      </ul>
      {disableTarget ? (
        <Modal
          title={`Выключить ${disableTarget.name}?`}
          cancelLabel="Отмена"
          confirmLabel="Выключить"
          confirmDisabled={busy}
          onCancel={() => { if (!savingRef.current) setDisableTarget(null); }}
          onConfirm={() => save("Выключаем компанию…", "Не удалось выключить компанию.", async () => {
            try {
              await disableCompany(disableTarget.id);
              await reload();
            } finally {
              setDisableTarget(null);
            }
          })}
        >
          Сотрудники этой компании больше не смогут войти.
        </Modal>
      ) : null}
    </section>
  );
}

function MatchingModePicker({ name, value, onChange, disabled }) {
  return (
    <ModePicker
      name={name}
      disabled={disabled}
      value={normalizeMatchingMode(value)}
      onChange={onChange}
      legend="Сопоставление"
      options={matchingModeOptions()}
    />
  );
}

function ChristinaProffModePicker({ name, value, onChange, disabled }) {
  return (
    <ModePicker
      name={name}
      disabled={disabled}
      value={normalizeChristinaProffMode(value)}
      onChange={onChange}
      legend="CHRISTINA PROFF"
      options={christinaProffModeOptions()}
    />
  );
}

function ModePicker({ name, value, onChange, legend, options, disabled }) {
  return (
    <fieldset disabled={disabled} className="space-y-2">
      <legend className="text-[13px] font-medium text-[var(--color-ink-faint)]">{legend}</legend>
      <div className="grid gap-2 sm:grid-cols-2">
        {options.map((option) => {
          const on = value === option.value;
          return (
            <label
              key={option.value}
              className={`flex cursor-pointer items-start gap-3 rounded-xl border p-3 ${
                on ? "border-[var(--color-brand)] bg-[var(--color-brand-soft)]" : "border-[var(--color-line)]"
              }`}
            >
              <input
                type="radio"
                className="sr-only"
                name={name}
                value={option.value}
                checked={on}
                onChange={() => onChange(option.value)}
              />
              <span
                className={`mt-0.5 grid h-5 w-5 shrink-0 place-items-center rounded-md border ${
                  on ? "border-[var(--color-brand)] bg-[var(--color-brand)] text-white" : "border-[var(--color-line)] bg-[var(--color-surface)]"
                }`}
              >
                {on ? <IconCheck className="h-3.5 w-3.5" /> : null}
              </span>
              <span>
                <span className="block text-[14px] font-medium">{option.label}</span>
                <span className="block text-[12px] leading-snug text-[var(--color-ink-faint)]">{option.hint}</span>
              </span>
            </label>
          );
        })}
      </div>
    </fieldset>
  );
}
