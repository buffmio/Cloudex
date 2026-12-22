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

export interface PasswordValidationResult {
  valid: boolean;
  lengthOk: boolean;
  categoriesOk: boolean;
  message: string | null;
}

/**
 * Counts how many of the 4 character categories are present in a password:
 * uppercase [A-Z], lowercase [a-z], digit [0-9], and non-alphanumeric non-whitespace special char.
 */
export function countPasswordCategories(pw: string): number {
  let count = 0;
  if (/[A-Z]/.test(pw)) count += 1;
  if (/[a-z]/.test(pw)) count += 1;
  if (/[0-9]/.test(pw)) count += 1;
  if (/[^A-Za-z0-9\s]/.test(pw)) count += 1;
  return count;
}

/**
 * Validates Cloudex console user password policy:
 * 8–128 characters and at least 3 of 4 character categories.
 */
export function validatePanelPassword(pw: string): PasswordValidationResult {
  const lengthOk = pw.length >= 8 && pw.length <= 128;
  const categoriesOk = countPasswordCategories(pw) >= 3;
  const valid = lengthOk && categoriesOk;

  let message: string | null = null;
  if (!lengthOk && !categoriesOk) {
    message = '密码长度需为 8–128 位，且包含大写字母、小写字母、数字、特殊字符中至少 3 类';
  } else if (!lengthOk) {
    message = '密码长度需为 8–128 位';
  } else if (!categoriesOk) {
    message = '密码需包含大写字母、小写字母、数字、特殊字符中至少 3 类';
  }

  return { valid, lengthOk, categoriesOk, message };
}

/**
 * Validates cloud VM initial login password policy (satisfies AWS / Azure / GCP complexity):
 * 12–72 characters and at least 3 of 4 character categories.
 */
export function validateVmPassword(pw: string): PasswordValidationResult {
  const lengthOk = pw.length >= 12 && pw.length <= 72;
  const categoriesOk = countPasswordCategories(pw) >= 3;
  const valid = lengthOk && categoriesOk;

  let message: string | null = null;
  if (!lengthOk && !categoriesOk) {
    message = '实例密码长度需为 12–72 位，且包含大写字母、小写字母、数字、特殊字符中至少 3 类';
  } else if (!lengthOk) {
    message = '实例密码长度需为 12–72 位';
  } else if (!categoriesOk) {
    message = '实例密码需包含大写字母、小写字母、数字、特殊字符中至少 3 类';
  }

  return { valid, lengthOk, categoriesOk, message };
}
