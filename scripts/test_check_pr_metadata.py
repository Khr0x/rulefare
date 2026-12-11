import unittest

from check_pr_metadata import validation_error


class PullRequestMetadataTests(unittest.TestCase):
    def test_naming_conventions(self):
        title = '[F2-T3.1] Document the platform API'
        cases = [
            ('feature/f2-t3.1', title, True),
            ('bugfix/f2-t3.1-go-1.27.5', title, True),
            ('feature/document-api', title, True),
            ('release/1.0.0', title, True),
            ('hotfix/1.0.1', title, True),
            ('fix/f2-t3.1', title, False),
            ('feature/F2-T3.1', title, False),
            ('feature/api/contract', title, False),
            ('feature/f2-t3.2', title, False),
            ('feature/f2-t3.1', 'Document the platform API', False),
            ('feature/f2-t3.1', '[F2-T3.1] ', False),
            ('feature/f2-t3.1', '[F2-T3.1] document the platform API', False),
        ]
        for branch, subject, valid in cases:
            with self.subTest(branch=branch, title=subject):
                self.assertEqual(validation_error(branch, subject) is None, valid)
