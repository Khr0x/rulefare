# Instrucciones para agentes en Rulefare

- Al iniciar cualquier tarea de Rulefare, consulta `$HOME/Documents/obsidian-khrox/rulefare/Tareas.md` y la nota de la fase correspondiente. Ahí se mantienen las prioridades, dependencias y criterios de aceptación.
- Trabaja en una rama de tarea desde el checkout habitual de Rulefare.
- Identifica la tarea con su fase e ID, por ejemplo `F2-T1.6`. Al comenzar a implementar, registra la rama y pasa la tarea a En curso. Al terminar una implementación desde OpenCode, aplica la skill `codex-validate`. El agente que coordina actualiza el estado en Obsidian y registra el commit, las pruebas y el enlace al informe.
- Durante una revisión independiente, entrega los hallazgos y la evidencia al agente que coordina. Marca una tarea como verificada cuando el informe cubra los criterios de aceptación del commit actual. Deja registradas las comprobaciones pendientes.
- Mantén el roadmap y las notas de planificación en Obsidian. Usa los documentos versionados del repositorio como referencia técnica. Si el vault no está disponible, indica que no pudiste consultar el estado de las tareas.

## Nombres de ramas

Usa prefijos Gitflow para las ramas de trabajo, con una clave de tarea o una descripción breve en minúsculas.

| Prefijo | Uso | Ejemplo |
|---|---|---|
| `feature/` | Funcionalidad, mejora o tarea de implementación | `feature/f2-t1.6` |
| `bugfix/` | Corrección planificada | `bugfix/f2-t2.3` |
| `release/` | Preparación de una versión | `release/1.0.0` |
| `hotfix/` | Corrección urgente en producción | `hotfix/1.0.1` |

El nombre describe el trabajo. Elige el prefijo por tipo de cambio, también cuando la rama la cree Codex u OpenCode.
