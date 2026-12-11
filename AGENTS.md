# Instrucciones para agentes en Rulefare

- Al iniciar cualquier tarea de Rulefare, consulta `$HOME/Documents/obsidian-khrox/rulefare/Tareas.md` y la nota de la fase correspondiente. Ahí se mantienen las prioridades, dependencias y criterios de aceptación.
- Trabaja en una rama de tarea desde el checkout habitual de Rulefare.
- Identifica la tarea con su fase e ID, por ejemplo `F2-T1.6`. Al comenzar a implementar, registra la rama y pasa la tarea a En curso. Al terminar una implementación desde OpenCode, aplica la skill `codex-validate`. El agente que coordina actualiza el estado en Obsidian y registra el commit, las pruebas y el enlace al informe.
- Durante una revisión independiente, entrega los hallazgos y la evidencia al agente que coordina. Marca una tarea como verificada cuando el informe cubra los criterios de aceptación del commit actual. Deja registradas las comprobaciones pendientes.
- Mantén el roadmap y las notas de planificación en Obsidian. Usa los documentos versionados del repositorio como referencia técnica. Si el vault no está disponible, indica que no pudiste consultar el estado de las tareas.

## Código y pruebas

- Sigue las convenciones del paquete y reutiliza sus tipos. Introduce una interfaz, un helper o una dependencia cuando resuelva una necesidad concreta del cambio.
- Para cambios en Go, aplica `gofmt`, ejecuta `go vet ./...` y prueba el paquete afectado. La CI ejecuta también la suite con PostgreSQL, el detector de carreras, los fuzzers y `govulncheck`.
- Añade una regla de lint cuando puedas mostrar el error recurrente que detecta y cómo corregirlo.
- Antes de añadir una prueba, identifica qué fallo concreto escaparía a la suite actual. Si ya hay una prueba que lo detecta, ejecútala. Para una corrección, busca el caso mínimo que falle antes y pase después. Agrupa en una tabla las variantes que ejerciten el mismo comportamiento.
- Elige el nivel que observe el riesgo. Comprueba el redondeo en `internal/money`, el aislamiento entre organizaciones contra PostgreSQL y el arranque del servicio con una prueba de humo.

## Ramas de trabajo

Al iniciar una tarea, actualiza `main` con `git pull --ff-only` desde esa rama y crea la rama de trabajo con `git switch -c <rama>`. Abre el PR hacia `main`.

Usa un prefijo Gitflow y una clave de tarea en minúsculas, una descripción breve o una versión. Después de la barra se admiten letras minúsculas y dígitos, con guiones o puntos entre grupos. Puedes añadir una descripción a la clave, por ejemplo `bugfix/f2-t2.7-go-1.27.5`.

| Prefijo | Uso | Ejemplo |
|---|---|---|
| `feature/` | Funcionalidad, mejora o tarea de implementación | `feature/f2-t1.6` |
| `bugfix/` | Corrección planificada | `bugfix/f2-t2.3` |
| `release/` | Preparación de una versión | `release/1.0.0` |
| `hotfix/` | Corrección urgente en producción | `hotfix/1.0.1` |

El nombre describe el trabajo. Elige el prefijo por tipo de cambio, también cuando la rama la cree Codex u OpenCode.

## Commits y pull requests

- Haz un commit cuando el cambio pueda explicarse y verificarse por separado. Incluye la corrección y su prueba de regresión en el mismo commit.
- Escribe los mensajes de commit en inglés. Usa el formato `[F2-T3.1] Document the platform API` en el asunto, con la clave de la tarea y una acción en imperativo. Añade un cuerpo si la decisión necesita contexto.
- Abre un PR por cambio que pueda revisarse y fusionarse de forma independiente. Abre un borrador cuando la primera versión pueda recibir feedback útil o ejecutar la CI. Sube las correcciones de revisión a la misma rama.
- Escribe el título y la descripción del PR en inglés. El título sigue el mismo formato que el commit. Cuando la rama comienza con una clave de tarea después de la barra, usa esa clave en el título. Completa la plantilla con el cambio, el motivo y las pruebas que realmente ejecutaste.
- La CI valida la rama y exige que el título incluya la clave `[F<n>-T<n>.<n>]`, un espacio y una acción que comience con mayúscula y describa qué cambia. En revisión, comprueba que la acción esté en inglés y en imperativo.
- Los PR hacia `main` requieren `test` y `pr-metadata`. Al abrir o reabrir el PR y al subir commits se ejecutan ambos. Editar el título o la descripción vuelve a ejecutar únicamente `pr-metadata`.
- Marca el PR listo cuando cubra los criterios de aceptación y tenga evidencia de pruebas. Un hallazgo bloquea si demuestra un incumplimiento o un riesgo concreto de seguridad, dinero o pérdida de datos. Lleva las ampliaciones de alcance al backlog. Si varias rondas discuten variantes del mismo caso, acuerda primero qué comportamiento debe cumplir toda esa familia de entradas.
- Para fusionar, usa *squash merge* con la CI verde en el último commit y los hallazgos bloqueantes resueltos.
