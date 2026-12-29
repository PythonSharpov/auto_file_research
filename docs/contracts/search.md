# Поиск в общем архиве

Все пути относятся к `/api/v1`. Для REST передайте персональный Bearer-ключ. Браузер отправляет cookie, Origin и X-CSRF-Token на POST. Чтение доступно viewer. Запросы передаются в JSON, текст и правила не попадают в адрес. [Схемы и ответы](openapi.json).

## Найти исходный файл

```bash
curl -fsS "$API/search/hashes" -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -d '{"hash":"900150983CD24FB0D6963F7D28E17F72"}'
```

Пример находит оригинал с байтами `abc`. Принимаются целые MD5, SHA-1, SHA-256 в ASCII hex. Необязательный algorithm принимает md5, sha1, sha256. Порядок по возрастанию SHA-256 сохраняет все совпадения коротких хешей. Неизвестный хеш даёт пустой items.

## Искать текст и события

```bash
curl -fsS "$API/search/query" -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -d '{"scope":"actions","field":"result","query":"demo-confg-1701","mode":"fuzzy","threshold":0.45}'
curl -fsS "$API/search/query" -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -d '{"scope":"uploads","filters":{"channel":"watcher","status":"duplicate","uploaded_from":"2026-01-03T00:00:00Z"}}'
```

| scope | Единица выдачи | field |
|---|---|---|
| files | Оригинал | name, format, mime, header |
| uploads | batch_id и position | name, actor_login, channel, status |
| nodes | Завершённый шаг | kind, node, port, rule, result, error, module, version, outcome |
| actions | Шаг с результатом действия | module, version, result |
| scans | Вход YARA в истории узла или архивной проверки | rule, error, outcome |

Без field поиск идёт по всем полям области. Имя ключа в пути отмечено суффиксом `#key`. Значения объектов и массивов сравниваются по отдельности. Алгоритм 1 выполняет NFC, Unicode case folding и NFC. Сохраняются исходные строки. exact сравнивает всё значение, literal ищет буквальную подстроку, включая %, _ и обратную косую черту. fuzzy требует три буквы или цифры и использует word_similarity строго выше threshold (0…1, по умолчанию 0.45). Короткие строки ищите через literal. Для запроса только по filters опустите query, mode, field и threshold.

Общие фильтры — sha256, format, min_size и max_size в байтах включительно, actor_id загрузившего, channel (web, rest, watcher), status (new, duplicate), uploaded_from и uploaded_to. Все условия поступления проверяются на одном событии. Время в UTC, нижняя граница включена, верхняя исключена. В nodes, actions и scans можно задать run_id, requested_by инициатора и node_id. Для nodes и actions есть module_id, module_version. В scans доступны checked_from, checked_to, outcome (match, no_match, error) и author_id автора архивной проверки. Последний несовместим с фильтрами запуска и узла.

Ответ содержит items, next_cursor и building. Пока building истинен, повторите запрос после заполнения индекса. Лучшая строка определяется оценкой, затем путём и порядком поля. Выдача отсортирована по убыванию оценки, времени и ключа. Для следующей страницы передайте next_cursor как cursor с теми же параметрами. Пустая строка означает конец. Подпись курсора действует до рестарта API. После рестарта начните с первой страницы.

Ограничения — 25 записей по умолчанию, limit от 1 до 100, до 512 символов в query, 8 КиБ на JSON поиска, 5 секунд на запрос к БД. Лимит двух методов чтения на один процесс — 120 запросов в минуту на пользователя и 1200 суммарно. Неверные параметры возвращают 422, превышение частоты — 429. Запросы не создают запусков графа.

## Сканирование оригиналов

```bash
curl -fsS "$API/search/yara" -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: demo-1701' -d '{"source":"rule demo { strings: $a = \"DEMO_ALPHA\" condition: $a }"}'
curl -fsS "$API/search/yara/$JOB" -H "Authorization: Bearer $KEY"
curl -fsS "$API/search/yara/$JOB/results?outcome=match" -H "Authorization: Bearer $KEY"
curl -fsS -X POST "$API/search/yara/$JOB/cancel" -H "Authorization: Bearer $KEY"
```

Запуск требует analyst. Укажите в JOB значение job_id из ответа 202. Повтор с тем же ключом и идентичным телом возвращает прежний снимок, другое тело даёт 409. Предел исходника — 256 КиБ UTF-8. У проверки синтаксиса в изолированном исполнителе есть 24 секунды. Ошибка правила даёт 422 с details.line (0, если номер недоступен), недоступность сервиса — 503. Лимит новых запусков на процесс — 10 в минуту для пользователя и 120 суммарно.

GET /search/yara и GET /search/yara/{job_id}/results принимают limit и cursor. История идёт от новых к старым, результаты упорядочены по SHA-256. Фильтры результатов — sha256 и outcome (match, no_match, error, cancelled). Пока remaining больше нуля, результаты частичные. Для полной выгрузки начните с первой страницы после завершения. Отменить может автор с действующим правом запуска либо admin. Повторная отмена безопасна. Исходный текст не входит в ответы.

В поиске по scans вид проверки указан в scan_kind. Для node откройте шаг в карточке оригинала по run_id и activation_id. Для archive откройте результаты job_id с фильтром sha256. Отменённые элементы без проверки доступны только в истории задания.
