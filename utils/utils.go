package utils

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/goark/errs"
	paapi5 "github.com/goark/pa-api"
	"github.com/goark/pa-api/entity"
	"github.com/goark/pa-api/query"
	"github.com/mattn/go-mastodon"
	"github.com/slack-go/slack"
)

var (
	EnvConfig Config

	configInitErr error
	once          sync.Once
	reportFailure bool = true
)

func Run(process func() error) {
	if err := initConfig(); err != nil {
		log.Println("Error loading configuration:", err)
		return
	}

	handler := func(ctx context.Context) (string, error) {
		err := process()
		if err != nil {
			if reportFailure {
				AlertToSlack(err, false)
			} else {
				log.Println("Error:", err)
				err = nil
			}
		}
		return "Processing complete: " + getFilename(), err
	}

	if IsLambda() {
		lambda.Start(handler)
	} else {
		handler(context.Background())
	}
}

func initConfig() error {
	if IsLambda() {
		once.Do(func() {
			ctx := context.Background()

			plainParams, err := getSSMParameters(ctx, "/myapp/plain", false)
			if err != nil {
				configInitErr = err
				return
			}

			secureParams, err := getSSMParameters(ctx, "/myapp/secure", true)
			if err != nil {
				configInitErr = err
				return
			}

			maps.Copy(plainParams, secureParams)

			paramMap := plainParams
			EnvConfig = Config{
				S3BucketName:                      paramMap["S3_BUCKET_NAME"],
				S3UnprocessedObjectKey:            paramMap["S3_UNPROCESSED_OBJECT_KEY"],
				S3PaperBooksObjectKey:             paramMap["S3_PAPER_BOOKS_OBJECT_KEY"],
				S3AuthorsObjectKey:                paramMap["S3_AUTHORS_OBJECT_KEY"],
				S3ExcludedTitleKeywordsObjectKey:  paramMap["S3_EXCLUDED_TITLE_KEYWORDS_OBJECT_KEY"],
				S3NotifiedObjectKey:               paramMap["S3_NOTIFIED_OBJECT_KEY"],
				S3UpcomingObjectKey:               paramMap["S3_UPCOMING_OBJECT_KEY"],
				S3PrevIndexNewReleaseObjectKey:    paramMap["S3_PREV_INDEX_NEW_RELEASE_OBJECT_KEY"],
				S3PrevIndexPaperToKindleObjectKey: paramMap["S3_PREV_INDEX_PAPER_TO_KINDLE_OBJECT_KEY"],
				S3PrevIndexSaleCheckerObjectKey:   paramMap["S3_PREV_INDEX_SALE_CHECKER_OBJECT_KEY"],
				S3CheckerConfigObjectKey:          paramMap["S3_CHECKER_CONFIG_OBJECT_KEY"],
				S3Region:                          paramMap["S3_REGION"],
				AmazonPartnerTag:                  paramMap["AMAZON_PARTNER_TAG"],
				AmazonAccessKey:                   paramMap["AMAZON_ACCESS_KEY"],
				AmazonSecretKey:                   paramMap["AMAZON_SECRET_KEY"],
				MastodonServer:                    paramMap["MASTODON_SERVER"],
				MastodonClientID:                  paramMap["MASTODON_CLIENT_ID"],
				MastodonClientSecret:              paramMap["MASTODON_CLIENT_SECRET"],
				MastodonAccessToken:               paramMap["MASTODON_ACCESS_TOKEN"],
				SlackBotToken:                     paramMap["SLACK_BOT_TOKEN"],
				SlackNoticeChannel:                paramMap["SLACK_NOTICE_CHANNEL"],
				SlackErrorChannel:                 paramMap["SLACK_ERROR_CHANNEL"],
				GitHubToken:                       paramMap["GITHUB_TOKEN"],
			}
		})
	} else {
		data, err := os.ReadFile("config.json")
		if err != nil {
			return err
		}

		if err := json.Unmarshal(data, &EnvConfig); err != nil {
			return err
		}
	}

	return configInitErr
}

func getSSMParameters(ctx context.Context, prefix string, withDecryption bool) (map[string]string, error) {
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, err
	}

	client := ssm.NewFromConfig(cfg)

	params := make(map[string]string)
	var nextToken *string

	for {
		input := &ssm.GetParametersByPathInput{
			Path:           aws.String(prefix),
			WithDecryption: aws.Bool(withDecryption),
			Recursive:      aws.Bool(true),
			NextToken:      nextToken,
		}

		output, err := client.GetParametersByPath(ctx, input)
		if err != nil {
			return nil, err
		}

		for _, param := range output.Parameters {
			key := strings.TrimPrefix(*param.Name, prefix+"/")
			params[key] = *param.Value
		}

		if output.NextToken == nil {
			break
		}
		nextToken = output.NextToken
	}

	return params, nil
}

func getFilename() string {
	const maxDepth = 50
	pcs := make([]uintptr, maxDepth)
	n := runtime.Callers(0, pcs)
	frames := runtime.CallersFrames(pcs[:n])

	var prevFrame *runtime.Frame

	for {
		frame, more := frames.Next()
		baseFile := filepath.Base(frame.File)
		if baseFile == "proc.go" {
			if prevFrame != nil {
				return prevFrame.File
			}
			return "unknown"
		}

		prevFrame = &frame
		if !more {
			break
		}
	}

	return "unknown"
}

func IsLambda() bool {
	return os.Getenv("AWS_LAMBDA_FUNCTION_NAME") != ""
}

func InitAWSConfig() (aws.Config, error) {
	cfg, err := config.LoadDefaultConfig(context.TODO(),
		config.WithRegion(EnvConfig.S3Region),
	)
	if err != nil {
		return aws.Config{}, fmt.Errorf("failed to load AWS config: %v", err)
	}
	return cfg, nil
}

func CreateClient() paapi5.Client {
	return paapi5.New(
		paapi5.WithMarketplace(paapi5.LocaleJapan),
	).CreateClient(
		EnvConfig.AmazonPartnerTag,
		EnvConfig.AmazonAccessKey,
		EnvConfig.AmazonSecretKey,
		paapi5.WithHttpClient(&http.Client{}),
	)
}

func GetS3Object(cfg aws.Config, objectKey string) ([]byte, error) {
	client := s3.NewFromConfig(cfg)

	input := &s3.GetObjectInput{
		Bucket: aws.String(EnvConfig.S3BucketName),
		Key:    aws.String(objectKey),
	}

	resp, err := client.GetObject(context.TODO(), input)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	return io.ReadAll(resp.Body)
}

func PutS3Object(cfg aws.Config, body, objectKey string) error {
	client := s3.NewFromConfig(cfg)

	_, err := client.PutObject(context.TODO(), &s3.PutObjectInput{
		Bucket:      aws.String(EnvConfig.S3BucketName),
		Key:         aws.String(objectKey),
		Body:        strings.NewReader(body),
		ACL:         types.ObjectCannedACLPrivate,
		ContentType: aws.String("application/json"),
	})
	return err
}

func FetchASINs(cfg aws.Config, objectKey string) ([]KindleBook, error) {
	body, err := GetS3Object(cfg, objectKey)
	if err != nil {
		return nil, err
	}

	var ASINs []KindleBook
	if err := json.Unmarshal(body, &ASINs); err != nil {
		return nil, err
	}

	return ASINs, nil
}

func FetchCheckerConfigs(cfg aws.Config) (*CheckerConfigs, error) {
	body, err := GetS3Object(cfg, EnvConfig.S3CheckerConfigObjectKey)
	if err != nil {
		return nil, err
	}

	var configs CheckerConfigs
	if err := json.Unmarshal(body, &configs); err != nil {
		return nil, err
	}

	reportFailure = configs.ReportFailure

	return &configs, nil
}

func UniqueASINs(slice []KindleBook) []KindleBook {
	seen := make(map[string]struct{})
	result := []KindleBook{}

	for _, s := range slice {
		if _, exists := seen[s.ASIN]; !exists {
			seen[s.ASIN] = struct{}{}
			result = append(result, s)
		}
	}

	return result
}

func SortByReleaseDate(books []KindleBook) {
	sort.Slice(books, func(i, j int) bool {
		if books[i].ReleaseDate.Time.After(books[j].ReleaseDate.Time) {
			return true
		} else if books[i].ReleaseDate.Time.Equal(books[j].ReleaseDate.Time) {
			return books[i].Title < books[j].Title
		}
		return false
	})
}

func GetBook(ASIN string, slice []KindleBook) KindleBook {
	for _, s := range slice {
		if ASIN == s.ASIN {
			return s
		}
	}
	return KindleBook{}
}

func MakeBook(item entity.Item, base KindleBook) KindleBook {
	price := (*item.OffersV2.Listings)[0].Price.Money.Amount

	createdAt := base.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}

	book := KindleBook{
		ASIN:         item.ASIN,
		Title:        item.ItemInfo.Title.DisplayValue,
		CurrentPrice: price,
		MaxPrice:     max(base.MaxPrice, price),
		URL:          item.DetailPageURL,
		CreatedAt:    createdAt,
	}

	if item.ItemInfo.ProductInfo.ReleaseDate != nil {
		book.ReleaseDate = item.ItemInfo.ProductInfo.ReleaseDate.DisplayValue
	}

	return book
}

func GetItems(cfg aws.Config, client paapi5.Client, asinChunk []string, initialRetrySeconds int, retryCount int) (*entity.Response, error) {
	q := query.NewGetItems(client.Marketplace(), client.PartnerTag(), client.PartnerType()).
		ASINs(asinChunk).
		EnableItemInfo().
		EnableOffersV2()

	body, err := requestWithBackoff(cfg, client, q, retryCount, initialRetrySeconds)
	if err != nil {
		return nil, err
	}

	res, err := entity.DecodeResponse(body)
	if err != nil {
		return nil, fmt.Errorf("json decode error: %w", err)
	}

	return res, nil
}

func CreateSearchQuery(client paapi5.Client, searchKey query.RequestFilter, searchValue string, maxPrice float64) *query.SearchItems {
	q := query.NewSearchItems(client.Marketplace(), client.PartnerTag(), client.PartnerType()).
		Search(searchKey, searchValue).
		Request(query.SearchIndex, "KindleStore").
		Request(query.SortBy, "NewestArrivals").
		Request(query.BrowseNodeID, "2293143051").
		Request(query.MinPrice, 22100).
		EnableItemInfo().
		EnableOffersV2()

	if maxPrice > 0 {
		q = q.Request(query.MaxPrice, maxPrice)
	}

	return q
}

func SearchItems(cfg aws.Config, client paapi5.Client, q *query.SearchItems, maxRetryCount int, initialRetrySeconds int) (*entity.Response, error) {
	body, err := requestWithBackoff(cfg, client, q, maxRetryCount, initialRetrySeconds)
	if err != nil {
		return nil, err
	}

	res, err := entity.DecodeResponse(body)
	if err != nil {
		return nil, fmt.Errorf("json decode error: %w", err)
	}

	return res, nil
}

func requestWithBackoff[T paapi5.Query](cfg aws.Config, client paapi5.Client, q T, maxRetryCount int, initialRetrySeconds int) ([]byte, error) {
	const maxWait = 30 * time.Second
	for i := range maxRetryCount {
		body, err := client.Request(q)
		if err == nil {
			PutMetric(cfg, "KindleBot/Usage", "PAAPISuccess")
			return body, nil
		}

		PutMetric(cfg, "KindleBot/Usage", "PAAPIFailure")
		if isRetryableError(err) {
			if i == maxRetryCount-1 {
				PutMetric(cfg, "KindleBot/Usage", "PAAPIMaxRetriesReached")
				return nil, fmt.Errorf("max retries reached, last error: %w", err)
			}

			waitTime := time.Duration(math.Pow(2, float64(i))) * time.Second * time.Duration(initialRetrySeconds)
			waitTime += time.Duration(rand.Intn(500)) * time.Millisecond
			if waitTime > maxWait {
				waitTime = maxWait
			}

			log.Printf("Rate limit hit. Retrying in %v... (error: %v)", waitTime, err)
			time.Sleep(waitTime)
			continue
		}

		return nil, err
	}

	return nil, fmt.Errorf("unexpected: loop completed without return")
}

func isRetryableError(err error) bool {
	if findStatusCode(err) == 429 {
		return true
	}
	if strings.Contains(err.Error(), "EOF") {
		log.Println(err.Error())
		return true
	}
	return false
}

func findStatusCode(err error) int {
	for err != nil {
		e, ok := err.(*errs.Error)
		if !ok {
			break
		}

		if val, ok := e.Context["status"]; ok {
			return val.(int)
		}

		if e.Cause != nil {
			err = e.Cause
		} else {
			err = e.Err
		}
	}
	return 0
}

func FetchNotifiedASINs(cfg aws.Config, now time.Time) (map[string]KindleBook, error) {
	books, err := FetchASINs(cfg, EnvConfig.S3NotifiedObjectKey)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch notified ASINs: %w", err)
	}
	m := make(map[string]KindleBook)
	for _, b := range books {
		if b.ReleaseDate.After(now) {
			m[b.ASIN] = b
		}
	}
	return m, nil
}

func SaveNotifiedASINs(cfg aws.Config, notifiedMap map[string]KindleBook) error {
	if len(notifiedMap) == 0 {
		return nil
	}
	return saveASINsFromMap(cfg, notifiedMap, EnvConfig.S3NotifiedObjectKey)
}

func SaveUpcomingASINs(cfg aws.Config, upcomingMap map[string]KindleBook) error {
	if len(upcomingMap) == 0 {
		return nil
	}
	currentUpcoming, err := FetchASINs(cfg, EnvConfig.S3UpcomingObjectKey)
	if err != nil {
		return fmt.Errorf("failed to fetch upcoming ASINs: %w", err)
	}

	for _, b := range currentUpcoming {
		upcomingMap[b.ASIN] = b
	}

	return saveASINsFromMap(cfg, upcomingMap, EnvConfig.S3UpcomingObjectKey)
}

func saveASINsFromMap(cfg aws.Config, m map[string]KindleBook, key string) error {
	var list []KindleBook
	for _, book := range m {
		list = append(list, book)
	}
	SortByReleaseDate(list)
	return SaveASINs(cfg, list, key)
}

func SaveASINs(cfg aws.Config, ASINs []KindleBook, objectKey string) error {
	prettyJSON, err := json.MarshalIndent(ASINs, "", "    ")
	if err != nil {
		return err
	}

	return PutS3Object(cfg, strings.ReplaceAll(string(prettyJSON), `\u0026`, "&"), objectKey)
}

func ProcessSlot(cfg aws.Config, itemCount int, cycleDays float64, prevIndexKey string) (int, bool, time.Time, error) {
	if itemCount == 0 {
		return 0, false, time.Time{}, fmt.Errorf("no items available")
	}

	index, nextExecutionTime := GetIndexAndNextExecutionTime(itemCount, cycleDays)

	if !IsLambda() {
		return index, true, nextExecutionTime, nil
	}

	format := GetCountFormat(itemCount)

	prevIndexBytes, err := GetS3Object(cfg, prevIndexKey)
	if err != nil {
		return 0, false, time.Time{}, fmt.Errorf("failed to fetch prev_index: %w", err)
	}
	prevIndex, _ := strconv.Atoi(string(prevIndexBytes))

	if prevIndex == index {
		skipLogFormat := fmt.Sprintf("Not my slot, skipping (%s / %s), next execution: %s (%s)", format, format, FormatTimeJST(nextExecutionTime), FormatExecutionInterval(nextExecutionTime))
		log.Printf(skipLogFormat, index+1, itemCount)
		return index, false, nextExecutionTime, nil
	}

	return index, true, nextExecutionTime, nil
}

func GetIndexAndNextExecutionTime(itemCount int, cycleDays float64) (int, time.Time) {
	if itemCount <= 0 {
		return 0, time.Now()
	}

	secondsPerCycle := int64(cycleDays * 24 * 60 * 60)
	nowUnix := time.Now().Unix()
	secondsInCycle := nowUnix % secondsPerCycle

	index := getIndexFromCycleTime(itemCount, secondsPerCycle, secondsInCycle)
	nextExecutionTime := getNextExecutionTime(index, itemCount, secondsPerCycle, nowUnix-secondsInCycle, nowUnix)

	return index, nextExecutionTime
}

func getIndexFromCycleTime(itemCount int, secondsPerCycle int64, secondsInCycle int64) int {
	return int(secondsInCycle * int64(itemCount) / secondsPerCycle)
}

func getNextExecutionTime(currentIndex, itemCount int, secondsPerCycle int64, cycleStartUnix int64, nowUnix int64) time.Time {
	nextIndex := (currentIndex + 1) % itemCount
	nextSlotStartInCycle := int64(nextIndex) * secondsPerCycle / int64(itemCount)

	nextExecutionUnix := cycleStartUnix + nextSlotStartInCycle

	if nextExecutionUnix <= nowUnix {
		nextExecutionUnix += secondsPerCycle
	}

	return time.Unix(nextExecutionUnix, 0)
}

func FormatTimeJST(t time.Time) string {
	return t.In(time.FixedZone("JST", 9*60*60)).Format("2006-01-02 15:04:05")
}

func FormatExecutionInterval(nextExecutionTime time.Time) string {
	return fmt.Sprintf("%.3f min", time.Until(nextExecutionTime).Minutes())
}

func GetCountFormat(itemCount int) string {
	digits := len(fmt.Sprintf("%d", itemCount))
	return fmt.Sprintf("%%0%dd", digits+1)
}

func LogAndNotify(message string, sendToSlack bool) {
	log.Println(message)
	if sendToSlack {
		if _, err := TootMastodon(message); err != nil {
			AlertToSlack(fmt.Errorf("failed to post to Mastodon: %v", err), false)
		}
	}
	if err := PostToSlack(message, EnvConfig.SlackNoticeChannel); err != nil {
		AlertToSlack(fmt.Errorf("failed to post to Slack: %v", err), false)
	}
}

func AlertToSlack(err error, withMention bool) error {
	if withMention {
		return PostToSlack(fmt.Sprintf("<@U0MHY7ATX> %s\n```%v```", getFilename(), err), EnvConfig.SlackErrorChannel)
	} else {
		return PostToSlack(fmt.Sprintf("%s\n```%v```", getFilename(), err), EnvConfig.SlackErrorChannel)
	}
}

func PostToSlack(message string, targetChannel string) error {
	api := slack.New(EnvConfig.SlackBotToken)

	_, _, err := api.PostMessage(
		targetChannel,
		slack.MsgOptionText(message, false),
	)
	return err
}

func TootMastodon(message string) (*mastodon.Status, error) {
	c := mastodon.NewClient(&mastodon.Config{
		Server:       EnvConfig.MastodonServer,
		ClientID:     EnvConfig.MastodonClientID,
		ClientSecret: EnvConfig.MastodonClientSecret,
		AccessToken:  EnvConfig.MastodonAccessToken,
	})

	return c.PostStatus(context.Background(), &mastodon.Toot{Status: message, Visibility: "public"})
}

func UpdateGist(gistID, filename, markdown string) error {
	payload := GistPayload{
		Files: GistFiles{
			filename: {
				Content: markdown,
			},
		},
	}

	url := fmt.Sprintf("https://api.github.com/gists/%s", gistID)

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	req, err := http.NewRequest("PATCH", url, bytes.NewBuffer(jsonData))
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "token "+EnvConfig.GitHubToken)
	req.Header.Set("Content-Type", "application/json")

	var client http.Client
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return nil
}

func UpdateBookGist(gistID, filename string, books []KindleBook, includeCreatedAt bool) error {
	var lines []string
	for _, book := range books {
		title := book.Title
		if strings.Contains(title, "モンスターコミックス") {
			title = title + " 👹"
		}
		linkTitle := ""
		if includeCreatedAt && !book.CreatedAt.IsZero() {
			linkTitle = fmt.Sprintf(` "created_at=%s"`, book.CreatedAt.In(time.FixedZone("JST", 9*60*60)).Format("2006-01-02"))
		}
		lines = append(lines, fmt.Sprintf("* [[%s]%s (%.0f円)](%s%s)", book.ReleaseDate.Format("2006-01-02"), title, book.CurrentPrice, book.URL, linkTitle))
	}

	markdown := fmt.Sprintf("## 合計 %d冊\n%s", len(books), strings.Join(lines, "\n"))

	return UpdateGist(gistID, filename, markdown)
}

func PutMetric(cfg aws.Config, namespace, metricName string) error {
	cw := cloudwatch.NewFromConfig(cfg)
	_, err := cw.PutMetricData(context.TODO(), &cloudwatch.PutMetricDataInput{
		Namespace: aws.String(namespace),
		MetricData: []cwtypes.MetricDatum{
			{
				MetricName: aws.String(metricName),
				Value:      aws.Float64(1.0),
				Unit:       cwtypes.StandardUnitCount,
				Timestamp:  aws.Time(time.Now()),
			},
		},
	})
	return err
}

func PrintPrettyJSON(v any) {
	prettyJSON, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return
	}

	fmt.Println(strings.ReplaceAll(string(prettyJSON), `\u0026`, "&"))
}
