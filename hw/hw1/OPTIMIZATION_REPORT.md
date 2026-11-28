# V3 — измерения и две оптимизации

Дата: 2026-11-27. Трек А, lite. Ветка `hw1`, база `lesson-5`, commit `4a150509941bfb34d7fd889b04394d4fbca01a0b`. Замеры выполнены до итогового коммита: версии каждого эксперимента зафиксированы в `image.txt` и `source-sha256.json` соответствующего каталога.

## 1. Условия и воспроизводимость

- Локальный Mac16,7, arm64, 24 GiB RAM; Docker Desktop / Engine 28.1.1, host Go 1.27.2, Go сервиса 1.27.4. Lite выбран как режим стенда, а не из-за недостатка RAM. soldout: 2 CPU / 512 MiB, PostgreSQL: 1 CPU / 512 MiB (штатный lite override); pgx 40, PgBouncer 20 + 5 reserve. Лимиты не повышались между замерами. Точный Compose — `compose.yaml` каждого запуска.
- Отдельный проект `hw1-v3`, перед каждым запуском пересоздаются только его тома. Seed 4000 мест на мероприятие, два seated-сектора по 1000. Начальная пустота holds/tickets проверяется в `initial.txt`, статистика SQL сбрасывается.
- V3: 10 с прогрева, 3 с паузы, 60 с измерения при 20 сессиях/с, seed 101. uniform: 50/50 между секторами; hot: 80/20. N=1/2/3/4 с долями 10/50/20/20%; покупка 30%, остальные освобождают места; 10% повторов ключа.
- PSP: задержка 300 мс, отказы 0; mailgw: отказы 0; sampling трасс 100%; `EVENTBUS_BUFFER=40000` введён до первого запуска. Эти параметры одинаковы во всех версиях.
- CPU профиль: 20 с внутри измерительной фазы. SQL включает прогрев и всю нагрузку; k6 метрики `v3_*` — только измерительную фазу. Скорости считаем как count/60: стандартный Counter rate ошибочно делит здесь на длительность вместе с прогревом.
- Перед I1–I7 ожидаем нулевую очередь событий и ещё 3 с; repair-команд не выполняем. В каждом принятом прогоне k6 и checker завершаются с кодом 0. В legacy JSON k6 значение `false` внутри `thresholds` означает отсутствие нарушения порога.
- Сборка и тесты не запускались одновременно с принятыми замерами. `baseline/hot` исключён из сравнения из-за параллельного запуска тестов; заменён `baseline-clean/hot`. `opt2/hot` исключён из-за скачка времени окружения и таймаута профиля; заменён `opt2-clean/hot`. Причины сохранены в `measurement-note.txt`, исходные артефакты не удалены.

Запуск из `soldout`: `python3 tools/v3-benchmark.py <stage> uniform` и затем `... <stage> hot`. Каталоги существующих прогонов не перезаписываются. Для старого образа используйте его Docker tag и `--source-manifest` с сохранёнными хэшами. Теги: `soldout:v3-baseline`, `soldout:v3-opt1`, `soldout:v3-opt2`; перед запуском нужный образ получает тег `soldout:lesson-4`.

## 2. Основной результат

Ни один baseline SLO не был красным. Найдены и сокращены две измеримые издержки нового пути; насыщение CPU и предел пропускной способности этим экспериментом не установлены. Скорость задаётся генератором, поэтому уменьшение задержки не выдаётся за рост RPS.

| Версия | Режим | group p50 / p95 / p99, мс | Групп/с | Мест/с | Paid/с | 5xx / тех. ошибки / 409 / dropped | I1–I7 |
|---|---|---|---:|---:|---:|---|---|
| [Baseline](artifacts/v3/baseline/uniform/summary.json) | uniform | 5.20 / 7.25 / 9.18 | 20.02 | 50.02 | 5.98 | 0 / 0 / 0 / 0 | 0 нарушений |
| [Baseline](artifacts/v3/baseline-clean/hot/summary.json) | hot | 5.19 / 7.25 / 8.98 | 20.00 | 49.98 | 5.98 | 0 / 0 / 0 / 0 | 0 нарушений |
| [1. Кэш геометрии](artifacts/v3/opt1/uniform/summary.json) | uniform | 4.18 / 5.99 / 7.02 | 20.02 | 50.02 | 5.98 | 0 / 0 / 0 / 0 | 0 нарушений |
| [1. Кэш геометрии](artifacts/v3/opt1/hot/summary.json) | hot | 4.49 / 6.34 / 7.35 | 20.02 | 50.02 | 5.98 | 0 / 0 / 0 / 0 | 0 нарушений |
| [2. Пакетная запись](artifacts/v3/opt2/uniform/summary.json) | uniform | 4.00 / 5.52 / 6.63 | 20.02 | 50.02 | 5.98 | 0 / 0 / 0 / 0 | 0 нарушений |
| [2. Пакетная запись](artifacts/v3/opt2-clean/hot/summary.json) | hot | 4.09 / 5.68 / 7.17 | 20.00 | 49.98 | 5.98 | 0 / 0 / 0 / 0 | 0 нарушений |

Все новые группы успешны, integrity=1; число измеренных групп 1200–1201 из-за границы планирования, мест около 3000, оплаченных заказов 359. Это не ускорение за счёт отказов.

- uniform: кэш снизил p99 на 23.5%; пакетная запись — ещё на 5.6%; итог относительно baseline — 27.8%.
- hot: кэш снизил p99 на 18.2%; пакетная запись — ещё на 2.5%; итог относительно baseline — 20.2%.

Это единичные минутные прогоны, а не оценка статистической значимости. Особенно умеренный эффект второго изменения следует интерпретировать вместе с устойчивым сокращением числа SQL-команд, а не как гарантированный процент ускорения в production.

## 3. Гипотезы и независимые доказательства

### 1. Повторная загрузка неизменяемой геометрии

В baseline uniform `catalog.seats_by_sector`: 1402 вызова, 1 402 000 строк, 596.36 мс server execution. В сохранённом медленном HTTP-трейсе 42.262 мс загрузка геометрии заняла 5.235 мс. В CPU-профиле pgx Scan — 6.19% cumulative: строки нужно ещё декодировать в приложении. SQL, трейс и CPU согласуются с гипотезой о лишнем чтении одного и того же плана.

Исправление: `catalog/app.Service.SectorGeometry` хранит только неизменяемые метаданные и координаты, singleflight подавляет одновременную холодную загрузку. Возвращается копия среза, ошибки не кэшируются. Статусы занятости/продаж не кэшируются. Тесты: 50 параллельных обращений → одно чтение; изменение возвращённого среза не портит кэш; ошибка допускает повтор.

После исправления uniform: 2 чтения, 0.57 мс server execution вместо 596.36 мс. Повторный k6 показывает снижение хвоста в обоих режимах. Кэш требует неизменяемой планировки в рамках жизни процесса; динамическое редактирование потребует инвалидации.

### 2. Последовательные INSERT каждого hold и связи

В baseline uniform: 3496 `insert_hold` + 3496 `insert_group_item` + 1402 метаданных = 8394 SQL-команды записи. Server execution этих INSERT суммарно около 421 мс, однако клиент дополнительно платит за каждый round trip. В том же медленном трейсе для N=2 четыре поштучные записи занимают 2.626 + 2.503 + 7.597 + 0.979 = 13.705 мс. Это не доказательство чистого сетевого ожидания, но независимое от server execution измерение стоимости последовательных вызовов.

Исправление: `booking/adapters/pg.InsertGroup` делает три INSERT — метаданные, массив hold через unnest, массив связей через unnest. Вся операция остаётся в прежней транзакции; locks, лимит, повторная проверка доступности и обработка конфликта сохранены. Новая миграция не нужна. Тесты проверяют конфликт с занятым местом, откат всей группы, отмену контекста, конкурентные single/group и идемпотентность.

После второго исправления uniform: 1401 × 3 = 4203 команды записи; около 50% меньше, чем после первого изменения (8387). Нормализованные записи `insert_group_items` в pg_stat_statements могут быть разбиты на несколько строк — в отчёте их вызовы суммируются. Снижение server execution меньше снижения числа команд: сами строки всё равно вставляются. Профиль CPU uniform: baseline 1.94 с samples, opt1 1.71 с, opt2 1.75 с за окно 20 с. Для opt2 уменьшение CPU не заявляется.

### Что не оптимизировали

Перестройку выбора первых рядов и advisory-lock в try-lock/случайный поиск отложили: в принятых прогонах нет 409, нет dropped iterations, SLO выполнен; отдельный lock 7.096 мс в худшем трейсе не доказывает систематическую конкуренцию. Убирать повторную проверку занятости или кэшировать её как истину нельзя — это ослабит консистентность. Наибольший суммарный SQL — `catalog.bump_sector_version`, существующая проекция одиночного пути; её переработка и eventbus не засчитываются в две оптимизации V3. EXPLAIN доступности сохранён отдельно: в финальном uniform используется Index Only Scan по существующему `holds_taken_uidx`, 543 строки, 331 Heap Fetches, 0.374 мс execution. Наличие Heap Fetches означает, что чтение не полностью обходится без heap. Подзапрос seats в диагностике только формирует тот же массив ID, который приложение получает через catalog.api; в бизнес-код JOIN модулей не добавлен. Доказательства необходимости нового индекса нет.

## 4. Остальные шаги сценария

Все значения p50 / p95 / p99 в мс, только измерительная фаза.

| Версия / режим | order | pay | tickets | release | replay |
|---|---|---|---|---|---|
| Baseline / uniform | 2.11 / 3.28 / 4.10 | 305.35 / 307.79 / 309.71 | 0.66 / 1.27 / 1.70 | 0.99 / 1.50 / 2.71 | 0.58 / 1.44 / 2.46 |
| Baseline / hot | 2.10 / 3.29 / 4.46 | 305.37 / 307.37 / 309.22 | 0.65 / 1.24 / 1.55 | 1.01 / 1.47 / 2.46 | 0.61 / 1.33 / 1.78 |
| 1. Кэш геометрии / uniform | 2.13 / 3.07 / 3.94 | 305.46 / 307.84 / 310.59 | 0.68 / 1.28 / 1.80 | 1.02 / 1.46 / 2.09 | 0.60 / 1.25 / 1.87 |
| 1. Кэш геометрии / hot | 2.23 / 3.31 / 4.33 | 305.60 / 307.46 / 308.75 | 0.69 / 1.32 / 1.74 | 1.06 / 1.50 / 2.07 | 0.63 / 0.96 / 1.36 |
| 2. Пакетная запись / uniform | 2.30 / 3.28 / 4.39 | 305.82 / 308.00 / 309.10 | 0.74 / 1.39 / 1.76 | 1.09 / 1.53 / 2.27 | 0.66 / 1.31 / 1.94 |
| 2. Пакетная запись / hot | 2.31 / 3.17 / 4.28 | 305.85 / 308.12 / 310.79 | 0.72 / 1.32 / 1.61 | 1.09 / 1.54 / 2.26 | 0.68 / 1.39 / 2.48 |

## 5. SQL, профиль и трейсы

Top-5 по total_exec_time для каждого прогона; время сервера включает прогрев. Полный SQL, EXPLAIN, CPU-профиль и самый медленный **из найденных Tempo** трейсов лежат рядом с summary. Поиск возвращает не все HTTP-запросы: сохранённый трейс не объявляется глобальным максимумом.

### Baseline / uniform

[SQL](artifacts/v3/baseline/uniform/sql.csv), [CPU](artifacts/v3/baseline/uniform/cpu-top.txt), [CPU cumulative](artifacts/v3/baseline/uniform/cpu-cum.txt), [трейс](artifacts/v3/baseline/uniform/slow-trace.json), [EXPLAIN](artifacts/v3/baseline/uniform/explain-taken.txt), [I1–I7](artifacts/v3/baseline/uniform/invariants.txt).

| Запрос | Вызовы | Total, с |
|---|---:|---:|
| `catalog.bump_sector_version` | 6992 | 2.172 |
| `catalog.seats_by_sector` | 1402 | 0.596 |
| `booking.insert_hold` | 3496 | 0.191 |
| `booking.insert_group_item` | 3496 | 0.183 |
| `catalog.projection_upsert` | 4538 | 0.146 |

Сумма top-5: 3.288 с. Duration: 20s, Total samples = 1.94s ( 9.70%)

### Baseline / hot

[SQL](artifacts/v3/baseline-clean/hot/sql.csv), [CPU](artifacts/v3/baseline-clean/hot/cpu-top.txt), [CPU cumulative](artifacts/v3/baseline-clean/hot/cpu-cum.txt), [трейс](artifacts/v3/baseline-clean/hot/slow-trace.json), [EXPLAIN](artifacts/v3/baseline-clean/hot/explain-taken.txt), [I1–I7](artifacts/v3/baseline-clean/hot/invariants.txt).

| Запрос | Вызовы | Total, с |
|---|---:|---:|
| `catalog.bump_sector_version` | 6982 | 2.130 |
| `catalog.seats_by_sector` | 1400 | 0.568 |
| `booking.insert_hold` | 3491 | 0.200 |
| `booking.insert_group_item` | 3491 | 0.187 |
| `booking.group_taken` | 2800 | 0.177 |

Сумма top-5: 3.261 с. Duration: 20s, Total samples = 1.94s ( 9.70%)

### 1. Кэш геометрии / uniform

[SQL](artifacts/v3/opt1/uniform/sql.csv), [CPU](artifacts/v3/opt1/uniform/cpu-top.txt), [CPU cumulative](artifacts/v3/opt1/uniform/cpu-cum.txt), [трейс](artifacts/v3/opt1/uniform/slow-trace.json), [EXPLAIN](artifacts/v3/opt1/uniform/explain-taken.txt), [I1–I7](artifacts/v3/opt1/uniform/invariants.txt).

| Запрос | Вызовы | Total, с |
|---|---:|---:|
| `catalog.bump_sector_version` | 6986 | 2.164 |
| `booking.insert_hold` | 3493 | 0.201 |
| `booking.insert_group_item` | 3493 | 0.188 |
| `booking.group_taken` | 2802 | 0.152 |
| `catalog.projection_upsert` | 4535 | 0.152 |

Сумма top-5: 2.857 с. Duration: 20s, Total samples = 1.71s ( 8.55%)

### 1. Кэш геометрии / hot

[SQL](artifacts/v3/opt1/hot/sql.csv), [CPU](artifacts/v3/opt1/hot/cpu-top.txt), [CPU cumulative](artifacts/v3/opt1/hot/cpu-cum.txt), [трейс](artifacts/v3/opt1/hot/slow-trace.json), [EXPLAIN](artifacts/v3/opt1/hot/explain-taken.txt), [I1–I7](artifacts/v3/opt1/hot/invariants.txt).

| Запрос | Вызовы | Total, с |
|---|---:|---:|
| `catalog.bump_sector_version` | 6992 | 2.238 |
| `booking.insert_hold` | 3496 | 0.204 |
| `booking.insert_group_item` | 3496 | 0.195 |
| `booking.group_taken` | 2804 | 0.193 |
| `catalog.projection_upsert` | 4538 | 0.153 |

Сумма top-5: 2.983 с. Duration: 20s, Total samples = 1.77s ( 8.85%)

### 2. Пакетная запись / uniform

[SQL](artifacts/v3/opt2/uniform/sql.csv), [CPU](artifacts/v3/opt2/uniform/cpu-top.txt), [CPU cumulative](artifacts/v3/opt2/uniform/cpu-cum.txt), [трейс](artifacts/v3/opt2/uniform/slow-trace.json), [EXPLAIN](artifacts/v3/opt2/uniform/explain-taken.txt), [I1–I7](artifacts/v3/opt2/uniform/invariants.txt).

| Запрос | Вызовы | Total, с |
|---|---:|---:|
| `catalog.bump_sector_version` | 6986 | 2.342 |
| `booking.insert_group_holds` | 1401 | 0.190 |
| `booking.group_taken` | 2803 | 0.163 |
| `catalog.projection_upsert` | 4535 | 0.159 |
| `booking.insert_group_items` | 1264 | 0.147 |

Сумма top-5: 3.001 с. Duration: 20s, Total samples = 1.75s ( 8.75%)

### 2. Пакетная запись / hot

[SQL](artifacts/v3/opt2-clean/hot/sql.csv), [CPU](artifacts/v3/opt2-clean/hot/cpu-top.txt), [CPU cumulative](artifacts/v3/opt2-clean/hot/cpu-cum.txt), [трейс](artifacts/v3/opt2-clean/hot/slow-trace.json), [EXPLAIN](artifacts/v3/opt2-clean/hot/explain-taken.txt), [I1–I7](artifacts/v3/opt2-clean/hot/invariants.txt).

| Запрос | Вызовы | Total, с |
|---|---:|---:|
| `catalog.bump_sector_version` | 6988 | 2.288 |
| `booking.group_taken` | 2808 | 0.201 |
| `booking.insert_group_holds` | 1401 | 0.192 |
| `catalog.projection_upsert` | 4536 | 0.157 |
| `booking.insert_group_items` | 1279 | 0.148 |

Сумма top-5: 2.986 с. Duration: 20s, Total samples = 1.75s ( 8.75%)

## 6. Контроль старого пути hold

Исходный `k6/storm.js`, используемый `make storm`, запущен с `STORM_RATE=20`, `STORM_VUS=50`, `STORM_DURATION=60s`, seed 4000 и теми же лимитами; свежая БД для каждой версии. Это контроль при фиксированной частоте, не дефолтный шторм 1000 VU. У storm нет фиксированного random seed и прогрева, поэтому вариации смеси и хвостов ожидаемы. Команда: `python3 tools/v3-benchmark.py control-<stage> uniform --control --source-manifest <manifest>`; mode uniform здесь — только каталог, сценарий storm его не использует.

| Версия | hold p50 / p95 / p99, мс | HTTP failures | dropped | I1–I7 |
|---|---|---:|---:|---|
| [Baseline](artifacts/v3/control-baseline/uniform/summary.json) | 3.53 / 5.09 / 6.80 | 0 | 0 | 0 нарушений |
| [Кэш](artifacts/v3/control-opt1/uniform/summary.json) | 3.65 / 4.87 / 6.19 | 0 | 0 | 0 нарушений |
| [Пакетная запись](artifacts/v3/control-opt2/uniform/summary.json) | 3.64 / 4.82 / 6.52 | 0 | 0 | 0 нарушений |

Все три контрольных прогона прошли пороги; финальный p99 не выше baseline. Отсутствие статистически значимой деградации не доказывается одним прогоном. Поиск трейсов в этих контрольных артефактах был настроен на group, поэтому trace_count=0 ожидаем: storm не вызывает этот маршрут. Для V3 трейсы сохранены во всех принятых прогонах.

## 7. Проверки и применение ИИ

Финальные `make test`, `make lint-all` и `go test -race` — в [validation](artifacts/v3/validation/). Инварианты проверены после каждой нагрузки без восстановления данных. Буфер шины и исправление гонки пользовательского лимита относятся к корректности/ограничениям исходной точки и не считаются оптимизациями.

Codex реализовал сценарий, сбор артефактов, проанализировал SQL/CPU/трейсы, предложил кэш геометрии и пакетную запись, реализовал их и повторил замеры. Пользователь выбрал трек А/V3 и подтвердил план реализации. Предложения менять блокировки или кэшировать доступность отвергнуты по причинам выше. Ошибка агента: один baseline hot был запущен одновременно с тестами; это выявлено по хронологии команд, прогон исключён и повторён. Также после таймаута профиля сборщик улучшен: дожидается k6 и собирает остальные артефакты, возвращая ненулевой exit при ошибке профиля/нагрузки/checker. Ограничения измерений и исключённые прогоны явно сохранены.
