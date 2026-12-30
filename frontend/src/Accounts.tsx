import { useState, type FormEvent } from "react";
import {
  ArrowLeft,
  Check,
  Copy,
  KeyRound,
  LockKeyhole,
  Pencil,
  Plus,
  UserPlus,
  UserRound,
} from "lucide-react";
import {
  api,
  messageOf,
  type PersonalKey,
  type Session,
  type User,
  type UserChanges,
} from "./api";
import { Loading, Modal, Notice, Refresh } from "./common";
import { when } from "./format";
import { useData } from "./useData";

const roles: Record<User["role"], string> = {
  viewer: "Наблюдатель",
  analyst: "Аналитик",
  editor: "Редактор",
  admin: "Администратор",
};

const abilities: Record<User["role"], string> = {
  viewer: "Просмотр архива, истории, опубликованных версий и поиск по базе.",
  analyst:
    "Приём файлов, повторный анализ, проверка архива по YARA и пробы опубликованных модулей.",
  editor:
    "Все права аналитика, создание и проверка черновиков графов, групп, модулей и правил.",
  admin:
    "Управление пользователями, окружениями, публикацией и активацией версий. Полный доступ к архиву.",
};

function useAction() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function run(action: () => Promise<void>) {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      await action();
    } catch (cause) {
      setError(messageOf(cause));
    } finally {
      setBusy(false);
    }
  }
  return { busy, error, run };
}

function PasswordField({
  current = false,
  optional = false,
}: {
  current?: boolean;
  optional?: boolean;
}) {
  return (
    <label>
      {current
        ? "Текущий пароль"
        : optional
          ? "Новый пароль (необязательно)"
          : "Новый пароль"}
      <input
        type="password"
        name={current ? "current_password" : "password"}
        autoComplete={current ? "current-password" : "new-password"}
        required={!optional}
        minLength={12}
        maxLength={256}
      />
      {!current && <small>От 12 до 256 символов.</small>}
    </label>
  );
}

function Submit({ busy, text }: { busy: boolean; text: string }) {
  return (
    <div className="actions">
      <button type="submit" className="primary" disabled={busy}>
        {busy ? "Сохранение…" : text}
      </button>
    </div>
  );
}

function EditUser({
  csrf,
  user,
  onClose,
  onSaved,
}: {
  csrf: string;
  user?: User;
  onClose: () => void;
  onSaved: () => void;
}) {
  const [role, setRole] = useState<User["role"]>(user?.role ?? "viewer");
  const [enabled, setEnabled] = useState(user?.enabled ?? true);
  const { busy, error, run } = useAction();
  const [unchanged, setUnchanged] = useState(false);
  function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const data = new FormData(e.currentTarget);
    const password = String(data.get("password") ?? "");
    const login = String(data.get("login") ?? "");
    void run(async () => {
      if (user) {
        const change: UserChanges = {};
        if (role !== user.role) change.role = role;
        if (enabled !== user.enabled) change.enabled = enabled;
        if (password) change.password = password;
        if (!Object.keys(change).length) {
          setUnchanged(true);
          return;
        }
        await api.updateUser(csrf, user.id, change);
      } else await api.createUser(csrf, { login, role, password });
      onSaved();
    });
  }
  return (
    <Modal
      title={user ? "Доступ · " + user.login : "Новый пользователь"}
      busy={busy}
      onClose={onClose}
    >
      <form
        className="account-form"
        onSubmit={submit}
        onChange={() => setUnchanged(false)}
      >
        {!user && (
          <label>
            Логин
            <input
              name="login"
              autoFocus
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              required
              maxLength={64}
              pattern="[a-z0-9][a-z0-9_.\-]{2,63}"
            />
            <small>
              От 3 до 64 символов. Строчные латинские буквы и цифры, после
              первого символа также точка, дефис и подчёркивание.
            </small>
          </label>
        )}
        <label>
          Роль
          <select
            value={role}
            onChange={(e) => setRole(e.target.value as User["role"])}
          >
            {Object.entries(roles).map(([id, title]) => (
              <option key={id} value={id}>
                {title}
              </option>
            ))}
          </select>
          <small>{abilities[role]}</small>
        </label>
        {user && (
          <label className="toggle">
            <input
              checked={enabled}
              onChange={(e) => setEnabled(e.target.checked)}
              type="checkbox"
            />
            Разрешить вход
          </label>
        )}
        <PasswordField optional={!!user} />
        {user && (
          <p>
            Блокировка или смена пароля завершит все сеансы пользователя и
            отзовёт его ключи.
          </p>
        )}
        {unchanged && <p role="status">Изменений нет.</p>}
        {error && <Notice>{error}</Notice>}
        <Submit
          busy={busy}
          text={user ? "Сохранить" : "Создать пользователя"}
        />
      </form>
    </Modal>
  );
}

function Back() {
  return (
    <a className="back" href="#/archive">
      <ArrowLeft />К архиву
    </a>
  );
}

export function Users({ session }: { session: Session }) {
  const { data, error, loading, refresh } = useData(api.users);
  const [edit, setEdit] = useState<User | "create">();
  return (
    <main className="wrap">
      <Back />
      <div className="row account-title">
        <h1>Пользователи</h1>
        <button className="primary" onClick={() => setEdit("create")}>
          <UserPlus />
          Добавить пользователя
        </button>
      </div>
      <section className="panel accounts" aria-label="Учётные записи">
        <div className="row">
          <h2>Учётные записи</h2>
          <Refresh busy={loading} onClick={refresh} />
        </div>
        {error && <Notice retry={refresh}>{error}</Notice>}
        {loading && !data && <Loading />}
        <ul>
          {data?.items.map((user) => (
            <li key={user.id} className="account-row">
              <div className="account-name">
                <strong>{user.login}</strong>
                <small>Создана {when(user.created_at)}</small>
              </div>
              <span>{roles[user.role]}</span>
              <span
                className={"badge " + (user.enabled ? "succeeded" : "failed")}
              >
                {user.enabled ? "Активна" : "Заблокирована"}
              </span>
              {user.id === session.user.id ? (
                <a href="#/profile">Мой профиль</a>
              ) : (
                <button
                  className="outline"
                  aria-label={"Изменить доступ " + user.login}
                  onClick={() => setEdit(user)}
                >
                  <Pencil />
                  Изменить
                </button>
              )}
            </li>
          ))}
        </ul>
      </section>
      {edit && (
        <EditUser
          csrf={session.csrf_token}
          user={edit === "create" ? undefined : edit}
          onClose={() => setEdit(undefined)}
          onSaved={() => {
            setEdit(undefined);
            refresh();
          }}
        />
      )}
    </main>
  );
}

function ChangePassword({
  csrf,
  onSaved,
  onClose,
}: {
  csrf: string;
  onSaved: () => void;
  onClose: () => void;
}) {
  const { busy, error, run } = useAction();
  function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const data = new FormData(e.currentTarget);
    void run(async () => {
      await api.changePassword(csrf, {
        current_password: String(data.get("current_password")),
        new_password: String(data.get("password")),
      });
      onSaved();
    });
  }
  return (
    <Modal title="Смена пароля" busy={busy} onClose={onClose}>
      <form className="account-form" onSubmit={submit}>
        <PasswordField current />
        <PasswordField />
        <p>
          Все сеансы завершатся, а персональные ключи будут отозваны. Войдите
          снова с новым паролем.
        </p>
        {error && <Notice>{error}</Notice>}
        <Submit busy={busy} text="Изменить пароль" />
      </form>
    </Modal>
  );
}

function CreateKey({
  csrf,
  onClose,
  onCreated,
}: {
  csrf: string;
  onClose: () => void;
  onCreated: () => void;
}) {
  const { busy, error, run } = useAction();
  const [secret, setSecret] = useState("");
  const [copy, setCopy] = useState("");
  function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const data = new FormData(e.currentTarget);
    void run(async () => {
      const result = await api.createKey(csrf, {
        label: String(data.get("label")).trim(),
        days: Number(data.get("days")),
      });
      setSecret(result.token);
      onCreated();
    });
  }
  async function copySecret() {
    try {
      await navigator.clipboard.writeText(secret);
      setCopy("Скопировано");
    } catch {
      setCopy("Выделите ключ и скопируйте вручную.");
    }
  }
  return (
    <Modal
      title={secret ? "Ключ создан" : "Новый ключ"}
      busy={busy}
      onClose={onClose}
    >
      {secret ? (
        <div>
          <p>
            Сохраните ключ в безопасном месте. После закрытия окна его нельзя
            будет показать повторно.
          </p>
          <code className="token">{secret}</code>
          <div className="actions">
            <button className="outline" onClick={copySecret}>
              {copy === "Скопировано" ? <Check /> : <Copy />}Копировать
            </button>
            <button className="primary" onClick={onClose}>
              Готово
            </button>
          </div>
          {copy && <p role="status">{copy}</p>}
        </div>
      ) : (
        <form className="account-form" onSubmit={submit}>
          <label>
            Название ключа
            <input
              name="label"
              required
              autoFocus
              maxLength={64}
              autoComplete="off"
              pattern=".*\S.*"
            />
          </label>
          <label>
            Срок действия в днях
            <input
              type="number"
              name="days"
              min={1}
              max={365}
              defaultValue={30}
              required
            />
            <small>От 1 до 365 дней.</small>
          </label>
          {error && <Notice>{error}</Notice>}
          <Submit busy={busy} text="Выпустить ключ" />
        </form>
      )}
    </Modal>
  );
}

function RevokeKey({
  csrf,
  item,
  onClose,
  onRevoked,
}: {
  csrf: string;
  item: PersonalKey;
  onClose: () => void;
  onRevoked: () => void;
}) {
  const { busy, error, run } = useAction();
  return (
    <Modal title="Отозвать ключ?" onClose={onClose} busy={busy}>
      <p>
        Клиенты с ключом «<bdi>{item.label}</bdi>» сразу потеряют доступ.
        Выпущен {when(item.created_at)}.
      </p>
      {error && <Notice>{error}</Notice>}
      <div className="actions">
        <button className="outline" onClick={onClose} disabled={busy}>
          Отмена
        </button>
        <button
          className="primary danger"
          onClick={() =>
            void run(async () => {
              await api.revokeKey(csrf, item.id);
              onRevoked();
            })
          }
          disabled={busy}
        >
          Отозвать ключ
        </button>
      </div>
    </Modal>
  );
}

export function Profile({
  session,
  onPasswordChanged,
}: {
  session: Session;
  onPasswordChanged: () => void;
}) {
  const { data, error, loading, refresh } = useData(api.keys);
  const { user, csrf_token: csrf } = session;
  const [dialog, setDialog] = useState<"password" | "create" | PersonalKey>();
  const close = () => setDialog(undefined);
  return (
    <main className="wrap">
      <Back />
      <h1>Мой профиль</h1>
      <div className="profile-grid">
        <section className="panel profile-card">
          <div className="profile-icon">
            <UserRound />
          </div>
          <h2>{user.login}</h2>
          <strong>{roles[user.role]}</strong>
          <p>{abilities[user.role]}</p>
          <button className="outline" onClick={() => setDialog("password")}>
            <LockKeyhole />
            Сменить пароль
          </button>
        </section>
        <section className="panel accounts" aria-label="Персональные ключи">
          <div className="row">
            <h2>Ключи API</h2>
            <Refresh busy={loading} onClick={refresh} />
          </div>
          <p>Ключ даёт доступ к REST API с вашими текущими правами.</p>
          <button className="primary" onClick={() => setDialog("create")}>
            <Plus />
            Создать ключ
          </button>
          {error && <Notice retry={refresh}>{error}</Notice>}
          {loading && !data && <Loading />}
          {!data?.items.length && !loading && !error && (
            <div className="empty">
              <KeyRound />
              <strong>Нет персональных ключей</strong>
            </div>
          )}
          <ul>
            {data?.items.map((item) => {
              const expired = Date.parse(item.expires_at) <= Date.now();
              return (
                <li key={item.id} className="key-row">
                  <div className="account-name">
                    <strong>
                      <bdi>{item.label}</bdi>
                    </strong>
                    <small>Выпущен {when(item.created_at)}</small>
                    <small>
                      {item.revoked_at
                        ? "Отозван " + when(item.revoked_at)
                        : "Действует до " + when(item.expires_at)}
                    </small>
                  </div>
                  {item.revoked_at ? (
                    <span className="badge failed">Отозван</span>
                  ) : expired ? (
                    <span className="badge">Истёк</span>
                  ) : (
                    <button className="outline" onClick={() => setDialog(item)}>
                      Отозвать
                    </button>
                  )}
                </li>
              );
            })}
          </ul>
        </section>
      </div>
      {dialog === "password" && (
        <ChangePassword
          csrf={csrf}
          onClose={close}
          onSaved={onPasswordChanged}
        />
      )}
      {dialog === "create" && (
        <CreateKey csrf={csrf} onClose={close} onCreated={refresh} />
      )}
      {typeof dialog === "object" && (
        <RevokeKey
          csrf={csrf}
          item={dialog}
          onClose={close}
          onRevoked={() => {
            close();
            refresh();
          }}
        />
      )}
    </main>
  );
}
