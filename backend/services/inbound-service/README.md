# inbound-service — Приём писем и вложений из 1С

Внутренний gRPC-сервис, который принимает входящую почту 1С, доставленную CloudMailin на шлюз webhook-ом, и сохраняет её в изолированный контур хранения: отдельный инстанс PostgreSQL и отдельный S3-бакет `order-fill-inbound`. Сервис не читает Excel-файлы, не запускает обработку заказов и не общается с бизнес-сервисами в hot path приёма.

## Роль в системе

```mermaid
flowchart LR
    CloudMailin["CloudMailin"] -->|"HTTP webhook"| Gateway["gateway-service"]
    Gateway -->|"gRPC · IngestWebhook"| Inbound["inbound-service"]
    Inbound -->|"Метаданные писем"| DB[("Отдельная PostgreSQL")]
    Inbound -->|"Файлы писем и вложений"| S3[("Отдельный S3-бакет")]
    class Inbound focus
    classDef focus fill:#DCEEFF,stroke:#376697,color:#152943
```

Полученное письмо относится к компании по адресу отправителя. Оператор может просмотреть принятые письма и скачать вложения через шлюз.

[Обработка входящих писем](./internal/service/inbound/inbound.go) · [HTTP-обработчики приёма](../gateway-service/internal/transport/httpapi/inbound.go)

## Быстрый старт

Из корня репозитория запустите сервис с его PostgreSQL и MinIO. При старте он проверяет S3-бакет и применяет миграции.

```bash
docker compose -f deploy/docker-compose.yml up --build -d inbound-service
docker compose -f deploy/docker-compose.yml exec -T inbound-service wget -qO- http://localhost:8093/readyz
```

Внутренний gRPC API слушает порт 9101. Обработчик `/readyz` проверяет доступность PostgreSQL. Для запуска `go run ./cmd/inbound` из каталога сервиса требуется Go 1.26.11, а также `INBOUND_DATABASE_URL` и настройки `INBOUND_S3_*` для доступных с хоста PostgreSQL и S3.

## Возможности и границы ответственности

- Принимает письмо через webhook CloudMailin. Запись письма и метаданных всех вложений фиксируется одной транзакцией PostgreSQL.
- Для писем со стабильным `message_id` или заголовком Message-ID уникальный `provider_message_id` защищает от дубликатов, в том числе при доставке на две реплики.
- Вложения принимаются только как inline base64 `content`; URL не открываются (анти-SSRF). Одно вложение ограничено 20 МБ в раскодированном виде, всё тело запроса — 32 МБ.
- Текстовая и HTML-части письма сохраняются в собственной БД. Владельцу и администратору компании список писем и открытое письмо показывают имя и размер каждого вложения. В списке файл можно скачать. HTML открывается в изолированном iframe без разрешения скриптов.
- При неизвестном адресе, отправителе вне whitelist, отсутствии вложений или слишком большом вложении сохраняются только минимальные метаданные со статусом `error:*` — содержимое не хранится, ответ 200 (CloudMailin перестаёт ретраить).
- Отвечает за настройки приёма (platform-wide), адрес и `sender_email` компании (один ящик 1С), ленту сообщений и скачивание вложений для владельца компании.
- Не авторизует пользователей напрямую — роли приходят от gateway в `RequestMeta`, вложения защищены учётными данными собственного S3-инстанса.
- Не создаёт заказы и jobs — письма остаются в контуре до явного импорта. Автосоздание `order_fill` из вложения не делается: заданию нужны бланки поставщика и актор компании, которых нет на webhook.

## Архитектура

```text
cmd/inbound                        точка входа и graceful shutdown
internal/config                    переменные окружения и значения по умолчанию
internal/bootstrap                 запуск gRPC, HTTP health-сервера, миграций и S3-бакета
internal/transport/grpcapi         преобразование protobuf <-> domain и проверка ролей
internal/service/inbound           логика приёма webhook и management-операции
internal/storage/postgres          store: настройки, компании, сообщения, вложения
internal/storage/objectstore       S3/MinIO boundary для содержимого вложений
internal/migrate                   встроенная миграция схемы
internal/domain                    модель и ошибки контура
```

Зависимости workspace-модулей `../../pkg` и `../../proto` подключены через `replace` в `go.mod`. Общий `grpcutil` добавляет `x-request-id`, ограничивает сообщение размером 64 MiB и выполняет graceful shutdown при `SIGINT`/`SIGTERM`.

## gRPC API

Сервис реализует `orderfill.inbound.v1.InboundService`. Полный контракт находится в [`../../proto/orderfill/inbound/v1/inbound.proto`](../../proto/orderfill/inbound/v1/inbound.proto).


<!-- docs-sync:rpc -->
| RPC | Полный путь | Назначение |
| --- | --- | --- |
| `IngestWebhook` | `/orderfill.inbound.v1.InboundService/IngestWebhook` | Принимает raw-пейлоад CloudMailin от gateway. Требует worker-токен. |
| `GetSettings` | `/orderfill.inbound.v1.InboundService/GetSettings` | Возвращает глобальные настройки приёма. Требует роль `platform_admin`. |
| `UpdateSettings` | `/orderfill.inbound.v1.InboundService/UpdateSettings` | Включает/останавливает приём. Требует роль `platform_admin`. |
| `GetCompanyInbound` | `/orderfill.inbound.v1.InboundService/GetCompanyInbound` | Возвращает адрес приёма и `sender_email` компании. Требует роль `company_owner` или `company_admin` этой компании. |
| `UpdateCompanyInbound` | `/orderfill.inbound.v1.InboundService/UpdateCompanyInbound` | Сохраняет адрес приёма, `sender_email` и включение. Требует роль `company_owner`. |
| `ListMessages` | `/orderfill.inbound.v1.InboundService/ListMessages` | Лента писем компании с метаданными вложений. Требует роль владельца/админа компании. |
| `GetMessage` | `/orderfill.inbound.v1.InboundService/GetMessage` | Просмотр тела одного письма в plain text/HTML. Требует роль владельца/админа компании. |
| `GetMessageFile` | `/orderfill.inbound.v1.InboundService/GetMessageFile` | Скачивание одного сохранённого вложения. Требует роль владельца/админа компании. |
| `ListDeliveries` | `/orderfill.inbound.v1.InboundService/ListDeliveries` | Статус-лента поступлений без содержимого и вложений. Требует роль `platform_admin`. |
<!-- /docs-sync:rpc -->

REST/HTTP бизнес-API у сервиса нет. HTTP используется только для health endpoints. Публичный webhook-контур принимает gateway (`POST /api/v1/inbound/webhook`), он же является единственным вызывающим этот gRPC-сервис.

## Взаимодействия

CloudMailin присылает письмо на webhook gateway через заголовок `Authorization`.
В настройках CloudMailin укажите либо точное значение `INBOUND_WEBHOOK_TOKEN`,
либо добавьте к нему префикс схемы авторизации и пробел; gateway принимает оба варианта и сравнивает
секрет constant-time. Для HTTPS webhook используйте URL
`/api/v1/inbound/webhook`. Gateway передаёт raw-пейлоад сюда через
`IngestWebhook` (worker-токен). Сервис в одной транзакции записывает сообщение и
метаданные вложений в PostgreSQL, а сами тела вложений кладёт в S3-бакет
`order-fill-inbound` с отдельными `INBOUND_S3_*` учётными данными MinIO.
После успешного ingest gateway пишет в `audit-service` событие
`inbound_webhook_received` или `inbound_rejected` best-effort: падение аудита
не меняет HTTP-ответ CloudMailin. Управление настройками и чтение писем идёт
через те же gRPC-вызовы из gateway по запросу UI. Смена адреса компании даёт
`inbound_address_updated`.

## Конфигурация


<!-- docs-sync:env -->
| Переменная | По умолчанию | Обязательность и смысл |
| --- | --- | --- |
| `INBOUND_GRPC_ADDR` | `:9101` | Адрес gRPC listener. |
| `INBOUND_HEALTH_ADDR` | `:8093` | Адрес HTTP listener для `/healthz` и `/readyz`. |
| `INBOUND_ENV` | `APP_ENV`, затем `local` | Вне local `Validate` требует `INBOUND_DATABASE_URL`, S3 endpoint/bucket и не-дефолтные ключи. |
| `APP_ENV` | `local` | Общий fallback окружения; пустое значение и `local` включают local-режим. |
| `INBOUND_DATABASE_URL` | пусто | PostgreSQL контура приёма; вне local обязателен. |
| `WORKER_TOKEN` | `local-dev-worker-token` | Общий секрет для worker-вызовов от gateway; вне local обязателен, ≥16 байт. |
| `INBOUND_S3_ENDPOINT` | `minio:9000` | Endpoint S3/MinIO для вложений; вне local обязателен. |
| `INBOUND_S3_ACCESS_KEY` | `minioadmin` | Access key вложений; `minioadmin` вне local запрещён. |
| `INBOUND_S3_SECRET_KEY` | `minioadmin` | Secret key вложений; `minioadmin` вне local запрещён. Не коммитить. |
| `INBOUND_S3_BUCKET` | `order-fill-inbound` | Имя бакета вложений; вне local обязателен. |
| `INBOUND_S3_USE_SSL` | пусто | `true` включает TLS для S3-клиента. |
| `GRPC_TLS_MODE` | `insecure` | Читается из окружения; назначение см. config.go. |
| `GRPC_TLS_CERT_FILE` | пусто | Читается из окружения; назначение см. config.go. |
| `GRPC_TLS_KEY_FILE` | пусто | Читается из окружения; назначение см. config.go. |
| `GRPC_TLS_CA_FILE` | пусто | Читается из окружения; назначение см. config.go. |
| `GRPC_TLS_SERVER_NAME` | пусто | Необязательное имя для проверки TLS-сертификата исходящих gRPC-клиентов. |
<!-- /docs-sync:env -->

Приложение генерирует общий `grpcutil` также из `GRPC_TLS_*` переменных (как во всех сервисах workspace); локальный режим работает через `GRPC_TLS_MODE=insecure`.

## Docker и Compose

`Dockerfile` ожидает build context `backend/`, собирает `./cmd/inbound` с `CGO_ENABLED=0`, затем запускает бинарник от пользователя UID `10001` в Alpine 3.22. Например, из корня репозитория:

```bash
docker build -f backend/services/inbound-service/Dockerfile -t order-fill-inbound backend
```

Штатный compose включает сервис `inbound-service` и выделенный инстанс PostgreSQL `inbound-postgres` (host port `5433:5432`). Из корня репозитория весь стек запускается командой:

```bash
make up
```

Compose публикует порты только внутри своей сети через `expose`; для обращения с хоста используйте явный `ports` override или локальный запуск бинарника.

## Тесты

Из каталога сервиса:

```bash
GOWORK=off go test ./...
```

Из каталога `backend/` можно проверить все Go-модули:

```bash
make test
```

Тесты используют fake-store и fake-object-store и покрывают приём webhook: неизвестный адрес, дедупликацию, остановленный приём, отправителя вне whitelist, отсутствие вложений, успешную запись с объектом в S3, некорректный base64, превышение лимита вложения, нечувствительный к регистру whitelist и fallback content-type.

### Проверки на учебной PostgreSQL

Из каталога сервиса укажите DSN отдельной учебной базы и запустите

```bash
INBOUND_TEST_DATABASE_URL='postgresql://localhost/orderfill_test' \
  GOWORK=off go test -count=1 -v ./internal/storage/postgres -run '^TestInboundDatabaseChecklist$'
```

База должна существовать. Пользователю требуется право создавать схемы. Тест использует отдельную временную схему и удаляет её по завершении. Команда без DSN пропускает интеграционный тест. Для файлов используется тестовый адаптер со счётчиком записей.

| Кейс | Вход и проверка | Ожидаемый результат |
| --- | --- | --- |
| № 2. Ограничения | Прямые SQL-запросы с неизвестным статусом, отрицательными размерами, повторным ID, пустым обязательным полем (NULL) и отсутствующим родителем | PostgreSQL отклоняет записи. Нулевые размеры и все статусы из доменной модели допустимы |
| № 4. Откат | У последнего вложения повторяется первичный ключ первого. После исправления операция выполняется повторно | После ошибки 0 писем и 0 вложений, после исправления 1 письмо и 2 вложения |
| № 5. Повтор | Две реплики одновременно видят отсутствующий ID и получают одинаковое письмо. Затем письмо доставляется ещё раз | Три вызова успешны. В БД одно письмо и одно вложение. Хранилище получает один запрос записи |
| № 7. Миграция | В схеме 00001 заранее создаются компании, письмо и вложения. После перехода на актуальную схему сервис читает их PostgreSQL-адаптером | Сохраняются идентификаторы, ключ объекта и адрес отправителя. Неоднозначный адрес и некорректные исторические значения обнаруживаются без потери записей |

### Согласованность при повторной доставке

Транзакция резервирует `provider_message_id` через уникальный индекс. Из двух параллельных доставок PostgreSQL пропускает к записи объектов одного победителя. Вторая транзакция ждёт исхода первой. После её коммита повтор возвращает успех. После отката повтор может обработать письмо. Ожидание соединения, запись объектов и завершение транзакции ограничены контекстом RPC и общим тайм-аутом в одну минуту. Пока идёт загрузка, реплика занимает одно соединение с БД.

Ошибка S3 отменяет изменения в PostgreSQL. Между успешным PUT и коммитом возможен сбой, после которого в бакете останется объект без строки в БД. Для неизменённого вложения той же доставки повторная попытка использует прежний ключ, вычисленный из компании, ID провайдера, позиции и хеша содержимого. При отсутствии стабильного ID сервис присваивает доставке новый идентификатор.

### Проверка старой схемы перед обновлением

Для схемы 00001 сначала проверьте адреса, которые миграция 00003 перенесёт из `allowed_from` в `sender_email`. В версиях 00003–00005 выполните тот же запрос для колонки `sender_email` вместо `allowed_from[1]`.

```sql
SELECT lower(allowed_from[1]) AS sender, array_agg(company_id) AS companies
FROM company_inbound
WHERE coalesce(allowed_from[1], '') <> ''
GROUP BY lower(allowed_from[1]) HAVING count(*) > 1;
```

Если найден общий отправитель, уточните адрес каждой компании, обновите исходные настройки и повторите миграцию. При конфликте 00006 транзакция миграций откатывается.

Миграция 00007 проверяет статусы писем, счётчики и размеры. Следующие запросы находят строки, требующие проверки владельцем данных.

```sql
SELECT id FROM inbound_message
WHERE status NOT IN ('received','processed','error:unknown_address','error:mismatch_from','error:no_attachments','error:too_large')
   OR total_bytes < 0 OR attachment_count < 0;
SELECT id FROM inbound_attachment WHERE size < 0;
SELECT * FROM inbound_settings WHERE webhook_count < 0 OR error_count < 0;
```

Новые записи проверяются сразу. Старые некорректные строки миграция оставляет для разбора, а ограничение получает признак `NOT VALID`. После сверки и исправления значений подтвердите ограничения. Команда в psql выводит и выполняет проверки только для этих четырёх правил в текущей схеме.

```sql
SELECT format('ALTER TABLE %s VALIDATE CONSTRAINT %I', conrelid::regclass, conname)
FROM pg_constraint
WHERE connamespace = current_schema()::regnamespace AND NOT convalidated
  AND conname IN ('inbound_message_valid_status', 'inbound_message_nonnegative_counts',
                  'inbound_attachment_nonnegative_size', 'inbound_settings_nonnegative_counts')
\gexec
```

## Эксплуатационные заметки и ограничения

- Пустой `INBOUND_DATABASE_URL` теперь завершает процесс с ошибкой (`inbound store is required`), а не с кодом 0.
- Логи пишутся в stdout в JSON на уровне `info`.
- Сервер завершает работу по `SIGINT`/`SIGTERM`; graceful timeout gRPC/HTTP — 10 секунд.
- Лимит частоты webhook живёт на gateway (`INBOUND_WEBHOOK_RPS` / `INBOUND_WEBHOOK_BURST`); inbound-service его не дублирует.
- В проекте нет server reflection и отдельной OpenAPI-спецификации для этого сервиса; источником истины служит protobuf-контракт, публичная спецификация webhook живёт в gateway `api/openapi.yaml`.
