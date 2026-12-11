import re
import sys


def validation_error(branch, title):
    if not re.fullmatch(r'(feature|bugfix|release|hotfix)/[a-z0-9]+(?:[.-][a-z0-9]+)*', branch):
        return 'Use a Gitflow branch name such as feature/f2-t3.1 or release/1.0.0.'

    task_key = r'F[0-9]+-T[0-9]+\.[0-9]+'
    title_match = re.fullmatch(rf'\[({task_key})\] [A-Z][a-z-]* \S.*', title)
    if not title_match:
        return 'Use a task key and an imperative summary, e.g. [F2-T3.1] Document the platform API.'

    branch_key = re.match(rf'({task_key})(?:[.-]|$)', branch.split('/', 1)[1], re.IGNORECASE)
    if branch_key and branch_key[1].upper() != title_match[1]:
        return f'Use the task key [{branch_key[1].upper()}] from the branch in the PR title.'
    return None


if __name__ == '__main__':
    sys.exit(validation_error(*sys.argv[1:]))
