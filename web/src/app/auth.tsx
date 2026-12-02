import { useQuery, useQueryClient } from "@tanstack/react-query";
import { LogIn, ShieldAlert } from "lucide-react";
import { createContext, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import {
  getManagementLoginHref,
  getManagementSession,
  isManagementApiEnabled,
  isManagementAuthFailure,
  subscribeManagementAuthFailures,
  type ManagementRequestError,
} from "./api";
import type { ManagementSession } from "./types";
import { Button, Panel } from "../components/ui";
import { ThemeToggle } from "../components/ThemeToggle";
import { ProductWordmark } from "../components/ProductWordmark";
import { changeLocale } from "./i18n";
import { PublicHomePage } from "../pages/PublicHomePage";

export type ManagementAuthStatus = "loading" | "unauthenticated" | "authenticated" | "suspended" | "error";

export type ManagementAuthContextValue = {
  managed: boolean;
  status: ManagementAuthStatus;
  session: ManagementSession | null;
  errorCode: string | null;
  authFailure: boolean;
  isAuthenticated: boolean;
  loginHref: string;
  retry: () => void;
};

const defaultAuth: ManagementAuthContextValue = {
  managed: false,
  status: "authenticated",
  session: null,
  errorCode: null,
  authFailure: false,
  isAuthenticated: true,
  loginHref: "/api/v1/auth/oidc/start?return_to=%2F",
  retry: () => undefined,
};

const ManagementAuthContext = createContext<ManagementAuthContextValue>(defaultAuth);

export function consumeAuthFailureFlag(): boolean {
  if (typeof window === "undefined") return false;
  const url = new URL(window.location.href);
  if (url.searchParams.get("auth") !== "failed") return false;
  url.searchParams.delete("auth");
  const query = url.searchParams.toString();
  window.history.replaceState({}, "", `${url.pathname}${query ? `?${query}` : ""}${url.hash}`);
  return true;
}

export function ManagementAuthProvider({ children, enabled = isManagementApiEnabled() }: { children: ReactNode; enabled?: boolean }) {
  const client = useQueryClient();
  const [suspended, setSuspended] = useState(false);
  const [authFailure, setAuthFailure] = useState(() => consumeAuthFailureFlag());
  const sessionQuery = useQuery<ManagementSession>({
    queryKey: ["management-session"],
    queryFn: getManagementSession,
    enabled,
    retry: false,
    staleTime: 30_000,
    // Only refresh a session the browser actually holds: polling while signed
    // out would write an authentication_required rejection every 5 minutes.
    refetchInterval: (query) => (query.state.data ? 300_000 : false),
  });
  const sessionRef = useRef<ManagementSession | null>(sessionQuery.data ?? null);
  useLayoutEffect(() => {
    sessionRef.current = sessionQuery.data ?? null;
  }, [sessionQuery.data]);

  useEffect(() => {
    if (!enabled) return;
    return subscribeManagementAuthFailures((_error: ManagementRequestError) => {
      setSuspended(Boolean(sessionRef.current));
      void client.cancelQueries({ predicate: (query) => query.queryKey[0] !== "management-session" });
    });
  }, [client, enabled]);

  useEffect(() => {
    if (sessionQuery.data) {
      setSuspended(false);
      setAuthFailure(false);
    }
  }, [sessionQuery.data]);

  const value = useMemo<ManagementAuthContextValue>(() => {
    if (!enabled) return defaultAuth;
    const error = sessionQuery.error;
    const errorCode = error instanceof Error && "code" in error && typeof error.code === "string" ? error.code : null;
    const status: ManagementAuthStatus = suspended
      ? "suspended"
      : sessionQuery.isPending
        ? "loading"
        : sessionQuery.data
          ? "authenticated"
          : error && isManagementAuthFailure(error)
            ? "unauthenticated"
            : error
              ? "error"
              : "unauthenticated";
    return {
      managed: true,
      status,
      session: sessionQuery.data ?? null,
      errorCode,
      authFailure,
      isAuthenticated: status === "authenticated",
      loginHref: getManagementLoginHref(),
      retry: () => void sessionQuery.refetch(),
    };
  }, [authFailure, enabled, sessionQuery.data, sessionQuery.error, sessionQuery.isPending, sessionQuery.refetch, suspended]);

  return <ManagementAuthContext.Provider value={value}>{children}</ManagementAuthContext.Provider>;
}

export function useManagementAuth(): ManagementAuthContextValue {
  return useContext(ManagementAuthContext);
}

export function ManagementAuthBoundary({ children }: { children: ReactNode }) {
  const auth = useManagementAuth();
  if (!auth.managed || auth.status === "authenticated") return <>{children}</>;

  if (auth.status === "suspended") {
    return <AuthErrorLayout titleKey="shell.sessionExpired" descriptionKey="shell.sessionExpiredText" loginLabelKey="shell.signInAgain" loginHref={auth.loginHref} />;
  }
  if (auth.status === "error") {
    return <AuthErrorLayout titleKey="shell.authUnavailable" descriptionKey="shell.authUnavailableText" loginLabelKey="shell.signInAgain" loginHref={auth.loginHref} retry={auth.retry} />;
  }
  return <PublicHomePage authFailure={auth.authFailure} normalizePath={auth.status !== "loading"} />;
}

function AuthErrorLayout({ titleKey, descriptionKey, loginLabelKey, loginHref, retry }: { titleKey: string; descriptionKey: string; loginLabelKey?: string; loginHref?: string; retry?: () => void }) {
  const { t, i18n } = useTranslation();
  const locale = i18n.language === "zh-CN" ? "zh-CN" : "en";
  const title = t(titleKey);
  useEffect(() => {
    if (typeof document !== "undefined") document.title = `${t("product")} · ${title}`;
  }, [i18n.language, t, title]);
  return <div className="auth-page" data-testid="auth-error-layout">
    <header className="auth-page-header">
      <div className="auth-page-header-inner">
        <div className="auth-page-brand"><img className="auth-page-brand-mark auth-page-brand-mark-light" src="/agent-vm-mark.svg?v=3" alt="" width={40} height={40} /><img className="auth-page-brand-mark auth-page-brand-mark-dark" src="/agent-vm-mark-inverse.svg?v=3" alt="" width={40} height={40} /><div><strong><ProductWordmark /></strong><span>{t("productSub")}</span></div></div>
        <div className="auth-page-header-actions">
          {loginHref && loginLabelKey ? <a className="ui-button ui-button-secondary auth-login-link" href={loginHref}><LogIn aria-hidden="true" /><span>{t(loginLabelKey)}</span></a> : null}
          {retry ? <Button variant="ghost" onClick={retry}>{t("common.retry")}</Button> : null}
          <ThemeToggle />
          <div className="auth-page-locale" role="group" aria-label={t("shell.language")}>
            <button type="button" className={locale === "zh-CN" ? "selected" : ""} aria-pressed={locale === "zh-CN"} onClick={() => void changeLocale("zh-CN")}>中</button>
            <button type="button" className={locale === "en" ? "selected" : ""} aria-pressed={locale === "en"} onClick={() => void changeLocale("en")}>EN</button>
          </div>
        </div>
      </div>
    </header>
    <main className="auth-page-main" aria-labelledby="auth-error-title">
      <div className="auth-page-layout">
        <section className="auth-page-statement">
          <div className="auth-page-signal" aria-hidden="true">
            <div className="auth-page-icon"><ShieldAlert /></div>
            <span className="auth-page-signal-line" />
            <span className="auth-page-signal-code">OIDC</span>
          </div>
          <div className="auth-page-copy"><h1 id="auth-error-title">{title}</h1><p>{t(descriptionKey)}</p></div>
        </section>
        <Panel className="auth-page-card" role="status" aria-live="polite">
          <div className="auth-page-card-top"><span className="auth-page-card-label">OIDC</span><span className="auth-page-card-status">{t("shell.oidcOnly")}</span></div>
          <div className="auth-page-card-copy"><h2>{t("shell.signInOidc")}</h2><p>{t("shell.signInText")}</p></div>
          <div className="auth-page-card-actions">
            {loginHref ? <a className="ui-button ui-button-primary auth-page-card-login" href={loginHref}><LogIn aria-hidden="true" /><span>{t("shell.signInOidc")}</span></a> : null}
            {retry ? <Button variant="secondary" onClick={retry}>{t("common.retry")}</Button> : null}
          </div>
        </Panel>
      </div>
    </main>
    <footer className="auth-page-footer">{t("shell.oidcOnly")}</footer>
  </div>;
}
