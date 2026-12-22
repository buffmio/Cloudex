// Copyright 2026 buffmio
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import { AlertCircle, Loader2 } from 'lucide-react';
import { useId, useRef, useState, type FormEvent } from 'react';
import { Navigate, useLocation, useNavigate } from 'react-router-dom';
import { CloudexBrandMark } from '../components/layout/CloudexBrandMark';
import { Button } from '../components/ui/Button';
import { Input } from '../components/ui/Input';
import { PasswordRuleList } from '../components/ui/PasswordRuleList';
import { ApiError } from '../lib/api';
import { useAuth } from '../lib/auth';
import { validatePanelPassword } from '../lib/password';

interface LocationState {
  from?: { pathname?: string; search?: string };
}

type InvalidField = 'username' | 'password' | 'confirmPassword' | null;

/**
 * Screen 07: Minimal obsidian monochrome Login & Initial Admin Setup screen (Doop 5HyHmayujO).
 */
export function LoginSetupPage() {
  const { user, isLoading, initialized, login, setup } = useAuth();
  const navigate = useNavigate();
  const location = useLocation();

  const [username, setUsername] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [password, setPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [errorMessage, setErrorMessage] = useState<string | null>(null);
  const [invalidField, setInvalidField] = useState<InvalidField>(null);

  const usernameRef = useRef<HTMLInputElement>(null);
  const passwordRef = useRef<HTMLInputElement>(null);
  const confirmPasswordRef = useRef<HTMLInputElement>(null);
  const errorId = useId();
  const passwordRulesId = useId();

  const locationState = location.state as LocationState | null;
  const rawPathname = locationState?.from?.pathname;
  const safePathname =
    rawPathname && rawPathname.startsWith('/') && !rawPathname.startsWith('//')
      ? rawPathname
      : null;
  const fromPath =
    safePathname && safePathname !== '/login'
      ? `${safePathname}${locationState?.from?.search ?? ''}`
      : '/';

  if (isLoading) {
    return (
      <main className="min-h-screen-dvh flex items-center justify-center gap-2 bg-[var(--color-ground)] text-[var(--color-ink-muted)] text-[13px]">
        <Loader2 size={16} strokeWidth={1.5} className="animate-spin shrink-0" aria-hidden="true" />
        <span>加载中…</span>
      </main>
    );
  }

  if (user) {
    return <Navigate to={fromPath} replace />;
  }

  const handleSubmit = async (event: FormEvent) => {
    event.preventDefault();
    setErrorMessage(null);
    setInvalidField(null);

    const trimmedUsername = username.trim();
    if (!trimmedUsername || /\s/.test(trimmedUsername)) {
      setInvalidField('username');
      setErrorMessage('请输入不含空格的用户名');
      usernameRef.current?.focus();
      return;
    }
    if (!password) {
      setInvalidField('password');
      setErrorMessage('请输入密码');
      passwordRef.current?.focus();
      return;
    }

    if (!initialized) {
      const pwCheck = validatePanelPassword(password);
      if (!pwCheck.valid) {
        setInvalidField('password');
        setErrorMessage(pwCheck.message ?? '密码不符合安全格式要求');
        passwordRef.current?.focus();
        return;
      }
      if (password !== confirmPassword) {
        setInvalidField('confirmPassword');
        setErrorMessage('两次输入的密码不一致');
        confirmPasswordRef.current?.focus();
        return;
      }
    }

    setSubmitting(true);
    try {
      if (!initialized) {
        await setup({
          username: trimmedUsername,
          display_name: displayName.trim() || undefined,
          password,
        });
      } else {
        await login(trimmedUsername, password);
      }
      navigate(fromPath, { replace: true });
    } catch (err) {
      if (err instanceof ApiError) {
        setErrorMessage(err.message);
      } else if (err instanceof Error) {
        setErrorMessage(err.message);
      } else {
        setErrorMessage('请求失败');
      }
    } finally {
      setSubmitting(false);
    }
  };

  const passwordDescribedBy =
    [
      !initialized ? passwordRulesId : null,
      invalidField === 'password' && errorMessage ? errorId : null,
    ]
      .filter(Boolean)
      .join(' ') || undefined;

  return (
    <main className="min-h-screen-dvh w-full bg-[var(--color-ground)] flex flex-col items-center justify-center px-4 py-8 gap-6">
      <div className="inline-flex items-center gap-2.5">
        <CloudexBrandMark size="md" />
        <span className="text-[18px] font-semibold text-[var(--color-ink)]">
          Cloudex
        </span>
      </div>

      <section className="w-full max-w-[400px] bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-sm)] p-8 flex flex-col gap-5">
        <div>
          <h1 className="text-[18px] font-semibold leading-[26px] text-[var(--color-ink)]">
            {initialized ? '登录 Cloudex' : '首次初始化管理员'}
          </h1>
          <p className="mt-1 text-[13px] text-[var(--color-ink-muted)]">
            {initialized ? '多云主机与运维管理平台' : '创建首位管理员账户'}
          </p>
        </div>

        <form onSubmit={(event) => void handleSubmit(event)} className="flex flex-col gap-4" noValidate>
          <div className="flex flex-col gap-1.5">
            <label
              htmlFor="auth-username"
              className="text-[13px] font-medium text-[var(--color-ink)]"
            >
              用户名
            </label>
            <Input
              ref={usernameRef}
              id="auth-username"
              name="username"
              type="text"
              size="lg"
              autoComplete="username"
              autoCorrect="off"
              autoCapitalize="none"
              spellCheck={false}
              aria-invalid={invalidField === 'username' ? true : undefined}
              aria-describedby={invalidField === 'username' && errorMessage ? errorId : undefined}
              value={username}
              onChange={(event) => {
                setUsername(event.target.value);
                if (invalidField) setInvalidField(null);
              }}
              disabled={submitting}
              className="w-full text-[14px]"
            />
          </div>

          {!initialized && (
            <div className="flex flex-col gap-1.5">
              <div className="flex items-center justify-between gap-2">
                <label
                  htmlFor="auth-display-name"
                  className="text-[13px] font-medium text-[var(--color-ink)]"
                >
                  显示名称
                </label>
                <span className="text-[12px] text-[var(--color-ink-muted)]">
                  可选
                </span>
              </div>
              <Input
                id="auth-display-name"
                name="display_name"
                type="text"
                size="lg"
                autoComplete="name"
                value={displayName}
                onChange={(event) => setDisplayName(event.target.value)}
                disabled={submitting}
                className="w-full text-[14px]"
              />
            </div>
          )}

          <div className="flex flex-col gap-1.5">
            <label
              htmlFor="auth-password"
              className="text-[13px] font-medium text-[var(--color-ink)]"
            >
              密码
            </label>
            <div className="relative flex items-center">
              <Input
                ref={passwordRef}
                id="auth-password"
                name="password"
                type={showPassword ? 'text' : 'password'}
                size="lg"
                autoComplete={initialized ? 'current-password' : 'new-password'}
                aria-invalid={invalidField === 'password' ? true : undefined}
                aria-describedby={passwordDescribedBy}
                value={password}
                onChange={(event) => {
                  setPassword(event.target.value);
                  if (invalidField) setInvalidField(null);
                }}
                disabled={submitting}
                className="w-full pr-14 text-[14px]"
              />
              <button
                type="button"
                aria-pressed={showPassword}
                aria-label={showPassword ? '隐藏密码' : '显示密码'}
                disabled={submitting}
                onClick={() => setShowPassword((prev) => !prev)}
                className="absolute right-2 h-7 px-2 rounded-[6px] text-[12px] text-[var(--color-ink-muted)] hover:bg-[var(--color-surface-subtle)] hover:text-[var(--color-ink)] cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] disabled:opacity-50"
              >
                {showPassword ? '隐藏' : '显示'}
              </button>
            </div>
            {!initialized && (() => {
              const pwCheck = validatePanelPassword(password);
              return (
                <PasswordRuleList
                  id={passwordRulesId}
                  className="mt-1"
                  rules={[
                    { key: 'length', satisfied: pwCheck.lengthOk, label: '长度 8–128 位' },
                    {
                      key: 'categories',
                      satisfied: pwCheck.categoriesOk,
                      label: '包含大写字母、小写字母、数字、特殊字符中至少 3 类',
                    },
                  ]}
                />
              );
            })()}
          </div>

          {!initialized && (
            <div className="flex flex-col gap-1.5">
              <label
                htmlFor="auth-confirm-password"
                className="text-[13px] font-medium text-[var(--color-ink)]"
              >
                确认密码
              </label>
              <Input
                ref={confirmPasswordRef}
                id="auth-confirm-password"
                name="confirm_password"
                type={showPassword ? 'text' : 'password'}
                size="lg"
                autoComplete="new-password"
                aria-invalid={invalidField === 'confirmPassword' ? true : undefined}
                aria-describedby={
                  invalidField === 'confirmPassword' && errorMessage ? errorId : undefined
                }
                value={confirmPassword}
                onChange={(event) => {
                  setConfirmPassword(event.target.value);
                  if (invalidField) setInvalidField(null);
                }}
                disabled={submitting}
                className="w-full text-[14px]"
              />
            </div>
          )}

          {errorMessage && (
            <div
              id={errorId}
              role="alert"
              className="rounded-[8px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] leading-5 text-[var(--color-status-danger)] flex items-center gap-2"
            >
              <AlertCircle size={14} strokeWidth={1.5} aria-hidden="true" className="shrink-0" />
              <span>{errorMessage}</span>
            </div>
          )}

          <Button
            type="submit"
            tone="primary"
            size="md"
            loading={submitting}
            className="mt-1 w-full h-10 text-[14px]"
          >
            {initialized ? '登录' : '创建管理员'}
          </Button>
        </form>
      </section>
    </main>
  );
}
