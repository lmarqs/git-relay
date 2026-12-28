package relay.lib_test

import data.relay.lib

test_a_file_is_called_by_its_path if lib.file_name("a", "1f") == "a"

test_a_file_without_a_path_is_called_by_its_id if lib.file_name("", "1f") == "1f"
